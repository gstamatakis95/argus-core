// Command diagrams draws every diagram in docs/diagrams. Run it after changing a drawing, and with -check in CI.
//
// Each file next to this one holds the diagrams of one or two docs. A diagram is two functions: the wide one places
// things by hand on a canvas 960 wide, and the one for a phone writes the same content from top to bottom. The texts
// they share are declared once, above them. See the package tools/draw.
package main

import (
	"fmt"

	"github.com/gstamatakis95/argus-knowledge-base/tools/draw"
)

// Short names for what every drawing uses.
type (
	canvas = draw.Canvas
	phone  = draw.Phone
	pt     = draw.Point
)

// book lists every diagram by file name.
var book = draw.Book{
	"overview":             {Wide: overview, Phone: overviewPhone},
	"features-map":         {Wide: featuresMap, Phone: featuresMapPhone},
	"correct-fact":         {Wide: correctFact, Phone: correctFactPhone},
	"ontology-ways":        {Wide: ontologyWays, Phone: ontologyWaysPhone},
	"evidence-needed":      {Wide: evidenceNeeded, Phone: evidenceNeededPhone},
	"evidence-share":       {Wide: evidenceShare, Phone: evidenceSharePhone},
	"checkup":              {Wide: checkup, Phone: checkupPhone},
	"phase-out":            {Wide: phaseOut, Phone: phaseOutPhone},
	"good-for":             {Wide: goodFor, Phone: goodForPhone},
	"fixed-list":           {Wide: fixedList, Phone: fixedListPhone},
	"history-views":        {Wide: historyViews, Phone: historyViewsPhone},
	"take-away":            {Wide: takeAway, Phone: takeAwayPhone},
	"ontology-and-facts":   {Wide: ontologyAndFacts, Phone: ontologyAndFactsPhone},
	"pipeline":             {Wide: pipeline, Phone: pipelinePhone},
	"three-readings":       {Wide: threeReadings, Phone: threeReadingsPhone},
	"same-thing":           {Wide: sameThing, Phone: sameThingPhone},
	"two-times":            {Wide: twoTimes, Phone: twoTimesPhone},
	"changelog":            {Wide: changelog, Phone: changelogPhone},
	"change-correction":    {Wide: changeOrCorrection, Phone: changeOrCorrectionPhone},
	"review":               {Wide: review, Phone: reviewPhone},
	"merging":              {Wide: merging, Phone: mergingPhone},
	"splitting":            {Wide: splitting, Phone: splittingPhone},
	"whole-ontologies":     {Wide: wholeOntologies, Phone: wholeOntologiesPhone},
	"learning":             {Wide: learning, Phone: learningPhone},
	"agent-checks":         {Wide: agentChecks, Phone: agentChecksPhone},
	"agent-builds":         {Wide: agentBuilds, Phone: agentBuildsPhone},
	"agent-ways":           {Wide: agentWaysWide, Phone: agentWaysPhone},
	"suggestions":          {Wide: suggestions, Phone: suggestionsPhone},
	"alerts":               {Wide: alerts, Phone: alertsPhone},
	"ask":                  {Wide: ask, Phone: askPhone},
	"ask-options":          {Wide: askOptions, Phone: askOptionsPhone},
	"ask-overview":         {Wide: overviews, Phone: overviewsPhone},
	"ask-order":            inRow("How a question for the most is answered", askOrder),
	"ask-judge":            inRow("How a model judges a broad question", askJudge),
	"themes-levels":        {Wide: themeLevels, Phone: themeLevelsPhone},
	"algorithm-themes":     inRow("From facts to themes", algorithmThemes),
	"themes-answer":        {Wide: themeAnswer, Phone: themeAnswerPhone},
	"themes-upkeep":        {Wide: themeUpkeep, Phone: themeUpkeepPhone},
	"reflect":              {Wide: reflects, Phone: reflectsPhone},
	"answer-tests":         {Wide: answerTests, Phone: answerTestsPhone},
	"answer-tests-sight":   {Wide: answerTestsSight, Phone: answerTestsSightPhone},
	"proof":                {Wide: proof, Phone: proofPhone},
	"files":                {Wide: files, Phone: filesPhone},
	"sheet":                {Wide: sheetToFacts, Phone: sheetToFactsPhone},
	"domains":              {Wide: domains, Phone: domainsPhone},
	"settings":             {Wide: settings, Phone: settingsPhone},
	"jobs":                 {Wide: jobs, Phone: jobsPhone},
	"extending":            {Wide: extending, Phone: extendingPhone},
	"embedding":            {Wide: embedding, Phone: embeddingPhone},
	"llm-gateway":          {Wide: gatewayPath, Phone: gatewayPathPhone},
	"model-choice":         {Wide: modelChoice, Phone: modelChoicePhone},
	"schema-tables":        {Wide: schemaTables, Phone: schemaTablesPhone},
	"upgrade":              {Wide: upgradeSteps, Phone: upgradeStepsPhone},
	"upgrade-way":          {Wide: upgradeWay, Phone: upgradeWayPhone},
	"upgrade-older":        {Wide: olderArgus, Phone: olderArgusPhone},
	"upgrade-two-releases": {Wide: twoReleases, Phone: twoReleasesPhone},
	"upgrade-touches":      {Wide: upgradeTouches, Phone: upgradeTouchesPhone},
	"on-one-machine":       {Wide: oneMachine, Phone: oneMachinePhone},
	"search-lives":         {Wide: searchLives, Phone: searchLivesPhone},
	"search-ranks":         {Wide: searchRanks, Phone: searchRanksPhone},
	"telemetry":            {Wide: telemetryPath, Phone: telemetryPathPhone},
	"dashboards":           {Wide: dashboards, Phone: dashboardsPhone},
	"trace":                {Wide: oneTrace, Phone: oneTracePhone},
	"swapping":             {Wide: swapping, Phone: swappingPhone},
	"tiers":                {Wide: tiers, Phone: tiersPhone},
	"readings-agree":       {Wide: readingsAgree, Phone: readingsAgreePhone},
	"published":            {Wide: published, Phone: publishedPhone},
	"ontology-read":        {Wide: ontologyRead, Phone: ontologyReadPhone},
	"ontology-copies":      {Wide: ontologyCopies, Phone: ontologyCopiesPhone},
	"ontology-speed":       {Wide: ontologySpeed, Phone: ontologySpeedPhone},
	"planned-change":       {Wide: plannedChange, Phone: plannedChangePhone},
	"algorithm-steps":      {Wide: algorithmSteps, Phone: algorithmStepsPhone},
	"algorithm-map":        {Wide: algorithmMap, Phone: algorithmMapPhone},
	"algorithm-facts":      inRow("From a text to a fact", algorithmFacts),
	"algorithm-ontology":   inRow("From words to an ontology", algorithmOntology),
	"algorithm-patterns":   inRow("From texts to a pattern", algorithmPatterns),
	"algorithm-topics":     inRow("From patterns to topics", algorithmTopics),
	"algorithm-merge":      {Wide: algorithmMerge, Phone: algorithmMergePhone},
	"algorithm-search":     {Wide: algorithmSearch, Phone: algorithmSearchPhone},
	"algorithm-decides":    {Wide: algorithmDecides, Phone: algorithmDecidesPhone},
	"reading-help":         {Wide: readingDiagram, Phone: readingDiagramPhone},
	"reading-scores":       {Wide: readingScores, Phone: readingScoresPhone},
	"layers":               {Wide: layers, Phone: layersPhone},
	"entries-load":         {Wide: entriesLoad, Phone: entriesLoadPhone},
	"ref-kinds":            {Wide: refKinds, Phone: refKindsPhone},
	"ref-fold":             {Wide: refFold, Phone: refFoldPhone},
	"stream-path":          {Wide: streamPath, Phone: streamPathPhone},
	"stream-crash":         {Wide: streamCrash, Phone: streamCrashPhone},
	"entries-windows":      {Wide: entriesWindows, Phone: entriesWindowsPhone},
	"entries-answer":       {Wide: entriesAnswer, Phone: entriesAnswerPhone},
	"new-document":         {Wide: newDocument, Phone: newDocumentPhone},
	"bench-loop":           {Wide: benchLoop, Phone: benchLoopPhone},
	"bench-locomo":         {Wide: benchLoCoMo, Phone: benchLoCoMoPhone},
	"bench-side-by-side":   {Wide: benchSideBySide, Phone: benchSideBySidePhone},
	"record-paths":         {Wide: recordPaths, Phone: recordPathsPhone},
	"record-kinds":         {Wide: recordKinds, Phone: recordKindsPhone},
	"record-mapping":       {Wide: recordMapping, Phone: recordMappingPhone},
	"record-links":         {Wide: recordLinks, Phone: recordLinksPhone},
	"record-items":         {Wide: recordItems, Phone: recordItemsPhone},
	"record-change":        {Wide: recordChange, Phone: recordChangePhone},
	"sorting-ways":         {Wide: sortingWays, Phone: sortingWaysPhone},
	"sorting-scores":       {Wide: sortingScores, Phone: sortingScoresPhone},
	"cluster-from":         {Wide: clusterFrom, Phone: clusterFromPhone},
	"cluster-labels":       {Wide: clusterLabels, Phone: clusterLabelsPhone},
	"pipeline-screens":     {Wide: pipelineScreens, Phone: pipelineScreensPhone},
	"explain-funnel":       {Wide: explainFunnel, Phone: explainFunnelPhone},
	"preset-trial":         {Wide: presetTrial, Phone: presetTrialPhone},
	"cluster-levels":       {Wide: clusterLevels, Phone: clusterLevelsPhone},
	"cluster-measures":     {Wide: clusterMeasures, Phone: clusterMeasuresPhone},
	"cluster-facts":        {Wide: clusterFacts, Phone: clusterFactsPhone},
	"cluster-names":        {Wide: clusterNames, Phone: clusterNamesPhone},
	"cluster-pin":          {Wide: clusterPin, Phone: clusterPinPhone},
	"taxonomy-tree":        {Wide: taxonomyTree, Phone: taxonomyTreePhone},
	"taxonomy-work":        {Wide: taxonomyWork, Phone: taxonomyWorkPhone},
	"taxonomy-place":       {Wide: taxonomyPlace, Phone: taxonomyPlacePhone},
	"taxonomy-swap":        {Wide: taxonomySwap, Phone: taxonomySwapPhone},
	"taxonomy-topdown":     {Wide: taxonomyTopDown, Phone: taxonomyTopDownPhone},
	"taxonomy-upkeep":      {Wide: taxonomyUpkeep, Phone: taxonomyUpkeepPhone},
	"livedoc-parts":        {Wide: livedocParts, Phone: livedocPartsPhone},
	"livedoc-refresh":      {Wide: livedocRefresh, Phone: livedocRefreshPhone},
	"livedoc-versions":     {Wide: livedocVersions, Phone: livedocVersionsPhone},
	"clone-moments":        {Wide: cloneMoments, Phone: cloneMomentsPhone},
	"clone-steps":          {Wide: cloneSteps, Phone: cloneStepsPhone},
	"sample-life":          {Wide: sampleLife, Phone: sampleLifePhone},
	"sample-parts":         {Wide: sampleParts, Phone: samplePartsPhone},
	"sample-story":         {Wide: sampleStory, Phone: sampleStoryPhone},
	"rules-path":           {Wide: rulesPath, Phone: rulesPathPhone},
	"rules-safe":           {Wide: rulesSafe, Phone: rulesSafePhone},
	"rules-borders":        {Wide: rulesBorders, Phone: rulesBordersPhone},
	"getting-in":           {Wide: gettingIn, Phone: gettingInPhone},
	"agent-connects":       {Wide: agentConnects, Phone: agentConnectsPhone},
	"agent-undo":           {Wide: agentUndo, Phone: agentUndoPhone},
	"agent-test":           {Wide: agentTest, Phone: agentTestPhone},
	"ways-in":              {Wide: waysIn, Phone: waysInPhone},
	"screens":              {Wide: screens, Phone: screensPhone},
	"screen-parts":         {Wide: screenParts, Phone: screenPartsPhone},
	"act-or-ask":           {Wide: actOrAsk, Phone: actOrAskPhone},
	"ui-cover":             {Wide: uiCover, Phone: uiCoverPhone},
	"review-flow":          {Wide: reviewFlow, Phone: reviewFlowPhone},
	"three-replies":        {Wide: threeReplies, Phone: threeRepliesPhone},
	"records":              {Wide: records, Phone: recordsPhone},
	"budget":               {Wide: budget, Phone: budgetPhone},
	"prompts":              {Wide: prompts, Phone: promptsPhone},
	"guidance-layers":      {Wide: guidanceLayers, Phone: guidanceLayersPhone},
	"providers":            {Wide: providersOf, Phone: providersOfPhone},
	"rate-limits":          {Wide: rateLimits, Phone: rateLimitsPhone},
	"same-tests":           {Wide: sameTests, Phone: sameTestsPhone},
	"search-walk":          {Wide: searchWalk, Phone: searchWalkPhone},
	"time-limit":           {Wide: timeLimit, Phone: timeLimitPhone},
	"reranker":             {Wide: reranker, Phone: rerankerPhone},
	"without-model":        {Wide: withoutModel, Phone: withoutModelPhone},
	"packages":             {Wide: packageLayers, Phone: packageLayersPhone},
	"access-model":         {Wide: accessModel, Phone: accessModelPhone},
	"access-roles":         {Wide: accessLadder, Phone: accessLadderPhone},
	"access-check":         {Wide: accessCheck, Phone: accessCheckPhone},
	"sign-in":              {Wide: signIn, Phone: signInPhone},
	"rules-states":         {Wide: rulesStates, Phone: rulesStatesPhone},
}

// main draws the book.
func main() { book.Main("docs/diagrams", ".") }

// The drawings of docs/pages/people-and-access.html: who comes in how, what a workspace
// holds and how a right is decided.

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

// The diagrams about agents that work with Argus: connecting one, trying and undoing its changes, and how its
// work is tested.

// alone is what core needs around it.
const alone = "One binary on your machine or server. Nothing else is needed."

// connections are the ways to connect an agent, with what each needs.
var connections = [][3]string{
	{"Claude Code", "The plugin", "Tools and a skill that teaches them"},
	{"Cursor, Codex, others", "An address and a token", "The same tools over HTTP"},
	{"An agent on the same machine", "argus mcp", "No server and no token"},
}

// agentConnects shows the three ways to connect an agent.
func agentConnects() *canvas {
	c := draw.New(960, 310, "Three ways to connect an agent to Argus")
	core := c.Box(700, 30, 230, 250, draw.Store, "Argus", alone)
	for i, x := range connections {
		y := 30 + float64(i)*89
		a := c.Box(30, y, 270, 72, draw.Agent, x[0])
		b := c.Box(360, y, 280, 72, draw.Plain, x[1], x[2])
		c.Across("", a.Right(0), b.X)
		c.Across("", b.Right(0), core.X)
	}
	return c
}

// agentConnectsPhone is agentConnects for a phone.
func agentConnectsPhone(p *phone) {
	for _, x := range connections {
		p.Box(draw.Agent, x[0])
		p.Down("")
		p.Box(draw.Plain, x[1], x[2])
		p.Skip()
	}
	p.Down("")
	p.Box(draw.Store, "Argus", alone)
}

// counts are what a job of the agent test is scored on.
var counts = [][2]string{
	{"Right", "The answer, or the suggestion that waits"},
	{"Sourced", "Only by facts it has read"},
	{"Calls", "How many it took"},
	{"Tokens", "How much it had to read"},
}

// agentTest shows how the agent test works.
func agentTest() *canvas {
	c := draw.New(960, 380, "The agent test: the same jobs for a script and for a model")
	jobs := c.Box(30, 130, 180, 100, draw.People, "14 jobs", "What was true in spring? This is wrong, fix it.")
	script := c.Box(270, 45, 200, 100, draw.Plain, "A script", "The shortest way that works. Free.")
	model := c.Box(270, 215, 200, 100, draw.Agent, "A model", "Finds its own way, with the skill and without")
	core := c.Box(530, 130, 170, 100, draw.Store, "Argus", "In memory, with sample data")
	c.Arrow("", jobs.Right(0), pt{X: 240, Y: 180}, pt{X: 240, Y: 95}, script.Left(0))
	c.Arrow("", jobs.Right(0), pt{X: 240, Y: 180}, pt{X: 240, Y: 265}, model.Left(0))
	c.Arrow("", script.Right(0), pt{X: 500, Y: 95}, pt{X: 500, Y: 180}, core.Left(0))
	c.Arrow("", model.Right(0), pt{X: 500, Y: 265}, pt{X: 500, Y: 180}, core.Left(0))
	c.Across("", core.Right(0), 760)
	for i, x := range counts {
		c.Box(760, 20+float64(i)*86, 170, 76, draw.Plain, x[0], x[1])
	}
	return c
}

// agentTestPhone is agentTest for a phone.
func agentTestPhone(p *phone) {
	p.Box(draw.People, "14 jobs", "What was true in spring? This is wrong, fix it.")
	p.Branch(func() {
		p.Box(draw.Plain, "A script", "The shortest way that works. Free.")
		p.Box(draw.Agent, "A model", "Finds its own way, with the skill and without")
	})
	p.Down("")
	p.Box(draw.Store, "Argus", "In memory, with sample data")
	p.Down("")
	p.Card(draw.Plain, "", counts...)
}

// changing are the steps of a change that an agent tries first.
var changing = [][2]string{
	{"Try it", "preview shows what would change, and nothing does"},
	{"Make it", "The answer holds the call that undoes it"},
	{"Undo it", "Everything is as it was before"},
}

// agentUndo shows a change that is tried, made and undone.
func agentUndo() *canvas {
	c := draw.New(960, 250, "Try a change, make it, undo it")
	var last draw.Rect
	for i, x := range changing {
		b := c.Box(30+float64(i)*320, 30, 260, 90, draw.Agent, x[0], x[1])
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	c.Box(350, 160, 260, 70, draw.Store, "Argus keeps", "What was before")
	return c
}

// agentUndoPhone is agentUndo for a phone.
func agentUndoPhone(p *phone) {
	for i, x := range changing {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.Agent, x[0], x[1])
	}
	p.Skip()
	p.Box(draw.Store, "Argus keeps", "What was before")
}

// The drawings of docs/pages/algorithms.html: the twenty-four steps with what can fill them, and what an algorithm
// may do.

// algorithmRows are the steps, the question each answers, and its algorithms.
var algorithmRows = [][4]string{
	{"reader", "What does this text say?", "heuristic", "model"},
	{"discovery", "Which kinds and links are there?", "evidence", ""},
	{"population", "Which facts fit the ontology?", "mapping", ""},
	{"resolution", "Are these two the same thing?", "weighted", ""},
	{"contradiction", "Does this end an older fact?", "rules", "model"},
	{"dedupe", "Do we have this fact already?", "near", ""},
	{"summaries", "What do we know about it?", "template", "model"},
	{"review_order", "What should a person check first?", "learned", ""},
	{"themes", "What hangs together?", "leiden", ""},
	{"patterns", "Which documents say the same?", "shared_words", ""},
	{"topics", "Which are about the same?", "kmeans", ""},
	{"cluster_names", "What is a topic called?", "words", "model"},
	{"cluster_labels", "Which label fits it?", "model", ""},
	{"cluster_map", "Where is it on the map?", "stress", ""},
	{"pattern_fields", "What do the places mean?", "words", "model"},
	{"cluster_explain", "What is a cluster about?", "numbers", "model"},
	{"cluster_check", "What may be wrong with it?", "distances", "model"},
	{"cluster_regroup", "Which topics go together?", "words", "model"},
	{"cluster_news", "What changed?", "numbers", "model"},
	{"taxonomy_build", "Which subjects are there?", "groups", "model, topdown"},
	{"taxonomy_names", "What is a subject called?", "words", "model"},
	{"taxonomy_filing", "Which subjects is it about?", "words", "model"},
	{"taxonomy_upkeep", "Does the tree still fit?", "counts", "model"},
	{"reranker", "Which result comes first?", "words", "model and 4 more"},
}

// algorithmSteps lines up the steps, each with its algorithms and a free place.
func algorithmSteps() *canvas {
	c := draw.New(960, 1745, "Twenty-four steps, and the algorithms that can fill each one")
	c.Text(30, 48, draw.Heading, "Step")
	c.Text(390, 48, draw.Heading, "Standard")
	c.Text(590, 48, draw.Heading, "Also there")
	c.Text(780, 48, draw.Heading, "Yours")
	for i, s := range algorithmRows {
		y := 66 + float64(i)*69
		c.Text(30, y+24, draw.Strong, s[0])
		c.Text(30, y+45, draw.Small, s[1])
		c.Across("", pt{X: 300, Y: y + 28}, 390)
		c.Box(390, y, 180, 56, draw.Agent, s[2])
		if s[3] != "" {
			c.Box(590, y, 170, 56, draw.Agent, s[3])
		}
		c.Box(780, y, 150, 56, draw.Quiet, "any name")
	}
	return c
}

// algorithmDecides shows the line between deciding and saving.
func algorithmDecides() *canvas {
	c := draw.New(960, 290, "An algorithm decides, and shared code does the rest")
	in := c.Box(30, 86, 170, 96, draw.Store, "What is known", "for example two entities and their facts")
	c.Area(250, 30, 250, 212, "You can swap this")
	algo := c.Box(270, 86, 210, 96, draw.Agent, "The algorithm", "answers one question: merge, suggest or leave alone")
	c.Area(550, 30, 380, 212, "This stays the same")
	for i, s := range [][2]string{
		{"Save it", "with its history"}, {"Ask a person", "when it is unsure"},
		{"Respect people", "what they fixed stays"}, {"Undo", "any change, any time"},
	} {
		c.Box(566+float64(i%2)*178, 76+float64(i/2)*78, 170, 66, draw.Plain, s[0], s[1])
	}
	c.Across("", in.Right(0), algo.X)
	c.Across("", algo.Right(0), 550)
	return c
}

// algorithmStepsPhone is algorithmSteps for a phone.
func algorithmStepsPhone(p *phone) {
	for _, s := range algorithmRows {
		pairs := [][2]string{{"Standard", s[2]}}
		if s[3] != "" {
			pairs = append(pairs, [2]string{"Also there", s[3]})
		}
		p.Area(s[0], func() {
			p.Say(draw.Small, s[1])
			p.Card(draw.Agent, "", pairs...)
		})
	}
	p.Box(draw.Quiet, "Yours", "Each step also takes one of your own, under any name.")
}

// algorithmDecidesPhone is algorithmDecides for a phone.
func algorithmDecidesPhone(p *phone) {
	p.Box(draw.Store, "What is known", "for example two entities and their facts")
	p.Down("")
	p.Area("You can swap this", func() {
		p.Box(draw.Agent, "The algorithm", "answers one question: merge, suggest or leave alone")
	})
	p.Down("")
	p.Area("This stays the same", func() {
		p.Pair(draw.Plain, []string{"Save it", "with its history"}, []string{"Ask a person", "when it is unsure"})
		p.Pair(draw.Plain, []string{"Respect people", "what they fixed stays"},
			[]string{"Undo", "any change, any time"})
	})
}

// How the algorithms work, in docs/pages/algorithms.html.

// algorithmKinds are the kinds of work, and the algorithms of each.
var algorithmKinds = [6][]string{
	{"Read texts", "Chunks by structure", "Hearst patterns", "Gleaning and voting", "Word alignment of quotes",
		"Logistic regression"},
	{"Build the ontology", "Support counts", "Union-find", "Jaccard similarity", "Weighted parents, no circles",
		"Lowest common ancestor"},
	{"Keep the graph right", "Blocking", "Ratcliff and Obershelp", "Adamic-Adar", "Edit distance",
		"Bitemporal versions"},
	{"Search and walk", "BM25", "Nearest vectors", "Breadth-first search", "Leiden communities",
		"Reciprocal Rank Fusion", "Maximal Marginal Relevance"},
	{"Group documents", "MinHash with LSH", "Average linkage", "Spherical k-means, Ward", "TF-IDF",
		"Multidimensional scaling"},
	{"Check and conclude", "Active learning", "Bayesian regression", "OWL 2 EL and RL", "Hitting set tree", "SHACL"},
}

// algorithmMap shows all kinds of work with their algorithms.
func algorithmMap() *canvas {
	c := draw.New(960, 430, "Six kinds of work, and the algorithms of each")
	for i, k := range algorithmKinds {
		c.Box(30+float64(i%3)*306, 30+float64(i/3)*190, 288, 176, draw.Agent, k[0], k[1:]...)
	}
	return c
}

// algorithmMapPhone is algorithmMap for a phone.
func algorithmMapPhone(p *phone) {
	for _, k := range algorithmKinds {
		p.Box(draw.Agent, k[0], k[1:]...)
	}
}

// stage is one step of an algorithm that is drawn as a row: its colour, its name and what it does.
type stage struct {
	tone draw.Tone
	name string
	does []string
}

// inRow draws five stages from left to right.
func inRow(title string, all []stage) draw.Diagram {
	return draw.Diagram{Wide: func() *canvas {
		c := draw.New(960, 180, title)
		for i, s := range all {
			b := c.Box(16+float64(i)*190, 20, 168, 140, s.tone, s.name, s.does...)
			if i > 0 {
				c.Across("", pt{X: b.X - 22, Y: 90}, b.X)
			}
		}
		return c
	}, Phone: func(p *phone) {
		for i, s := range all {
			if i > 0 {
				p.Down("")
			}
			p.Box(s.tone, s.name, s.does...)
		}
	}}
}

// algorithmFacts are the steps from a text to a fact.
var algorithmFacts = []stage{
	{draw.Source, "Cut", []string{"4,800 characters at most, between turns and headings"}},
	{draw.Agent, "Read", []string{"patterns and word lists, or a model that reads 3 times"}},
	{draw.Agent, "Hold against the text", []string{"no quote, no fact"}},
	{draw.Agent, "Fit to the ontology", []string{"by name, then by cosine from 0.8"}},
	{draw.Store, "Keep", []string{"below 0.75 it is marked for review"}},
}

// algorithmOntology are the steps from words to an ontology.
var algorithmOntology = []stage{
	{draw.Source, "Count", []string{"a class needs 2 examples in 2 documents"}},
	{draw.Agent, "Join words", []string{"client and customer share 80% of their examples"}},
	{draw.Agent, "Build the tree", []string{"enterprise plan goes under plan"}},
	{draw.Agent, "Join properties", []string{"works at and employed by connect the same pairs"}},
	{draw.Store, "Vote", []string{"what 2 of 3 readings have stays"}},
}

// algorithmPatterns are the steps from texts to a pattern.
var algorithmPatterns = []stage{
	{draw.Source, "Two reports", []string{"Error 3107 on db-07", "Error 4812 on db-12"}},
	{draw.Agent, "Blank out", []string{"Error _ on _", "both have one wording now"}},
	{draw.Agent, "Find partners", []string{"MinHash of 64 numbers, looked up by 16 keys"}},
	{draw.Agent, "Measure and link", []string{"runs of 3 words, average linkage"}},
	{draw.Store, "Cut the tree", []string{"at a distance of 0.4", "each branch is a pattern"}},
}

// algorithmTopics are the steps from patterns to topics.
var algorithmTopics = []stage{
	{draw.Source, "Vectors", []string{"one for each pattern, of its meaning or its words"}},
	{draw.Agent, "How many?", []string{"try 2 to 40, take the clearest silhouette"}},
	{draw.Agent, "Small groups", []string{"k-means makes 4 for each topic"}},
	{draw.Agent, "Merge", []string{"Ward joins the two that lose the least"}},
	{draw.Store, "Settle", []string{"every text goes to the nearest centre"}},
}

// algorithmThemes are the steps from facts to themes.
var algorithmThemes = []stage{
	{draw.Source, "Links", []string{"facts between two entities, by how many documents say so"}},
	{draw.Agent, "Move", []string{"each entity goes where it has the most links"}},
	{draw.Agent, "Cut", []string{"into parts that hang together"}},
	{draw.Agent, "Shrink", []string{"each part is one thing, then move again"}},
	{draw.Store, "Themes", []string{"those above 10 entities are split again"}},
}

// askJudge is how a model judges the groups of a broad question.
var askJudge = []stage{
	{draw.Plain, "Rules answer", []string{"groups or themes with sources", "free, and there at once"}},
	{draw.Agent, "Model scores", []string{"0 to 100 for what each group says", "with its sources"}},
	{draw.Plain, "Dropped early", []string{"groups without a score", "only themes that help are opened"}},
	{draw.Agent, "Model joins", []string{"the best points become one answer"}},
	{draw.Store, "Checked", []string{"every sentence names sources it was given"}},
}

// askOrder are the steps from a question for the most to its answer.
var askOrder = []stage{
	{draw.People, "Question", []string{"Which customer has the most incidents?"}},
	{draw.Agent, "Read it", []string{"a number for each customer", "incidents are counted"}},
	{draw.Agent, "Count", []string{"every fact that links the two", "each incident once"}},
	{draw.Agent, "Put in order", []string{"the most first, equal ones together"}},
	{draw.Store, "Answer", []string{"the numbers, with the facts behind them"}},
}

// mergeOutcomes are what becomes of a pair, and when.
var mergeOutcomes = [3][2]string{
	{"Merge", "name from 0.85 and shared from 0.5, or the same key"},
	{"Ask a person", "score from 0.55"},
	{"Keep apart", "anything else, or a veto"},
}

// outcomeTones are their colours.
var outcomeTones = [3]draw.Tone{draw.Store, draw.People, draw.Quiet}

// algorithmMerge shows how a pair of names is scored and decided.
func algorithmMerge() *canvas {
	c := draw.New(960, 320, "The score of two names, and what becomes of them")
	a := c.Box(30, 60, 170, 70, draw.Source, "ACME Corp.", "in a contract")
	b := c.Box(30, 190, 170, 70, draw.Source, "Acme", "in a call")
	name := c.Box(260, 50, 250, 90, draw.Agent, "The name, 0.6", "the same without Corp., so 0.97")
	company := c.Box(260, 180, 250, 90, draw.Agent, "What they share, 0.4",
		"both are linked to Ann Lee and the Pro plan")
	c.Across("", a.Right(0), name.X)
	c.Across("", b.Right(0), company.X)
	for i, o := range mergeOutcomes {
		c.Box(620, 20+float64(i)*98, 310, 84, outcomeTones[i], o[0], o[1])
	}
	c.Rule(name.Right(0), pt{X: 560, Y: name.Y + 45})
	c.Rule(company.Right(0), pt{X: 560, Y: company.Y + 45})
	c.Rule(pt{X: 560, Y: 62}, pt{X: 560, Y: 258})
	for i := range mergeOutcomes {
		c.Across("", pt{X: 560, Y: 62 + float64(i)*98}, 620)
	}
	return c
}

// algorithmMergePhone is algorithmMerge for a phone.
func algorithmMergePhone(p *phone) {
	p.Pair(draw.Source, []string{"ACME Corp.", "in a contract"}, []string{"Acme", "in a call"})
	p.Down("")
	p.Box(draw.Agent, "The name, 0.6", "the same without Corp., so 0.97")
	p.Box(draw.Agent, "What they share, 0.4", "both are linked to Ann Lee and the Pro plan")
	p.Down("")
	for i, o := range mergeOutcomes {
		p.Box(outcomeTones[i], o[0], o[1])
	}
}

// searchLists are the three ways to search, and what each is good at.
var searchLists = [3][2]string{
	{"BM25", "finds the words"},
	{"Nearest vectors", "find the meaning, or the spelling"},
	{"Links from the anchors", "find what is connected"},
}

// algorithmSearch shows three lists that become one.
func algorithmSearch() *canvas {
	c := draw.New(960, 330, "Three lists are fused by rank, then reranked")
	q := c.Box(20, 115, 160, 90, draw.People, "The question", "“Who runs the Acme account?”")
	fuse := c.Box(505, 105, 190, 110, draw.Agent, "Rank fusion", "weight divided by 60 plus the place, summed up")
	for i, s := range searchLists {
		b := c.Box(230, 20+float64(i)*100, 220, 90, draw.Agent, s[0], s[1])
		c.Rule(q.Right(0), b.Left(0))
		c.Rule(b.Right(0), fuse.Left(float64(i-1)*30))
	}
	last := c.Box(735, 105, 205, 110, draw.Store, "Rerank", "what covers most of the question comes first")
	c.Across("", fuse.Right(0), last.X)
	return c
}

// algorithmSearchPhone is algorithmSearch for a phone.
func algorithmSearchPhone(p *phone) {
	p.Box(draw.People, "The question", "“Who runs the Acme account?”")
	p.Down("")
	for _, s := range searchLists {
		p.Box(draw.Agent, s[0], s[1])
	}
	p.Down("")
	p.Box(draw.Agent, "Rank fusion", "weight divided by 60 plus the place, summed up")
	p.Down("")
	p.Box(draw.Store, "Rerank", "what covers most of the question comes first")
}

// The drawings of benchmarks/README.md: the loop of one change, several loops at once, and
// questions about long conversations.

// benchLoop goes round once: change, score, compare, decide.
func benchLoop() *canvas {
	c := draw.New(960, 390, "The loop: change the code, run make bench, read what moved")
	edit := c.Box(30, 40, 190, 96, draw.People, "Change the code", "you, or an agent working for you")
	run := c.Box(280, 40, 190, 96, draw.Agent, "make bench", "scores the change in about 5 seconds")
	diff := c.Box(530, 40, 400, 96, draw.Agent, "Compare",
		"every score of this run with the same score in benchmarks/results")
	c.Across("", edit.Right(0), run.X)
	c.Across("", run.Right(0), diff.X)
	worse := c.Box(280, 236, 190, 96, draw.Plain, "Something got worse", "exit code 1, with the scores that dropped")
	same := c.Box(530, 236, 185, 96, draw.Plain, "Nothing moved", "exit code 0, safe to commit")
	better := c.Box(745, 236, 185, 96, draw.Store, "Something got better", "make bench-save, then commit both")
	c.Arrow("", pt{X: 575, Y: 136}, pt{X: 575, Y: 186}, pt{X: 375, Y: 186}, worse.Top(0))
	c.Down("", pt{X: same.X + same.W/2, Y: 136}, same.Y)
	c.Down("", pt{X: better.X + better.W/2, Y: 136}, better.Y)
	c.Arrow("fix it and go again", worse.Left(0), pt{X: 125, Y: 284}, pt{X: 125, Y: 136})
	c.Text(30, 366, draw.Small,
		"No server, no model and no download. The same code always gives the same scores.")
	return c
}

// ideas are what the agents of the example try.
var ideas = []string{"stricter merging", "another way to read dates", "a new review order"}

// benchSideBySide shows agents that each try something in a checkout of their own.
func benchSideBySide() *canvas {
	c := draw.New(960, 370, "Several agents trying different ideas at the same time")
	start := c.Box(30, 129, 160, 80, draw.Store, "Your branch", "with its committed scores")
	pick := c.Box(770, 129, 160, 80, draw.People, "You", "keep the idea that scored best")
	c.Rule(pt{X: 190, Y: 169}, pt{X: 225, Y: 169})
	c.Rule(pt{X: 735, Y: 60}, pt{X: 735, Y: 278})
	c.Rule(pt{X: 225, Y: 60}, pt{X: 225, Y: 278})
	for i, idea := range ideas {
		y := 30 + float64(i)*109
		c.Box(260, y, 210, 60, draw.Quiet, "../argus-"+string(rune('a'+i)), "a checkout of its own")
		c.Box(500, y, 200, 60, draw.Agent, "make bench", idea)
		c.Across("", pt{X: 225, Y: y + 30}, 260)
		c.Across("", pt{X: 470, Y: y + 30}, 500)
		c.Rule(pt{X: 700, Y: y + 30}, pt{X: 735, Y: y + 30})
	}
	c.Across("", pt{X: 735, Y: start.Y + 40}, pick.X)
	c.Text(30, 346, draw.Small,
		"Each run keeps its data in its own memory, so the loops never wait for or disturb each other.")
	return c
}

// benchLoopPhone is benchLoop for a phone.
func benchLoopPhone(p *phone) {
	p.Narrow()
	edit := p.Box(draw.People, "Change the code", "you, or an agent working for you")
	p.Down("")
	p.Box(draw.Agent, "make bench", "scores the change in about 5 seconds")
	p.Down("")
	p.Box(draw.Agent, "Compare", "every score of this run with the same score in benchmarks/results")
	p.Branch(func() {
		p.Box(draw.Plain, "Something got worse",
			"exit code 1, with the scores that dropped. Fix it and go again.")
		p.Back(edit)
		p.Box(draw.Plain, "Nothing moved", "exit code 0, safe to commit")
		p.Box(draw.Store, "Something got better", "make bench-save, then commit both")
	})
	p.Say(draw.Small, "No server, no model and no download. The same code always gives the same scores.")
}

// benchSideBySidePhone is benchSideBySide for a phone.
func benchSideBySidePhone(p *phone) {
	p.Box(draw.Store, "Your branch", "with its committed scores")
	p.Branch(func() {
		for i, idea := range ideas {
			p.Box(draw.Agent, "../argus-"+string(rune('a'+i)), "a checkout of its own", "make bench: "+idea)
		}
	})
	p.Down("all three")
	p.Box(draw.People, "You", "keep the idea that scored best")
	p.Say(draw.Small, "Each run keeps its data in its own memory, so the loops never wait for or disturb each other.")
}

// benchLoCoMo shows a conversation going in chat by chat, and the questions about it.
func benchLoCoMo() *canvas {
	c := draw.New(960, 330, "Argus reads a long conversation, then answers questions about it")
	chats := c.Box(30, 40, 190, 96, draw.Plain, "Chats", "one after the other, in the order of their dates")
	learn := c.Box(290, 40, 280, 96, draw.Agent, "Argus learns",
		"classes and properties first, then facts, after every chat")
	known := c.Box(640, 40, 290, 96, draw.Store, "Ontology and facts", "their number is written down after each chat")
	c.Across("", chats.Right(0), learn.X)
	c.Across("", learn.Right(0), known.X)
	ask := c.Box(640, 200, 290, 96, draw.Agent, "Argus answers", "every question once, as on the Ask screen")
	judge := c.Box(290, 200, 280, 96, draw.Agent, "Answer tests", "a model holds each answer against the expected one")
	report := c.Box(30, 200, 190, 96, draw.People, "Report", "the score, why answers failed, how the ontology grew")
	c.Down("", known.Bottom(0), ask.Y)
	c.Arrow("", ask.Left(0), judge.Right(0))
	c.Arrow("", judge.Left(0), report.Right(0))
	return c
}

// benchLoCoMoPhone is benchLoCoMo for a phone.
func benchLoCoMoPhone(p *phone) {
	p.Box(draw.Plain, "Chats", "one after the other, in the order of their dates")
	p.Down("")
	p.Box(draw.Agent, "Argus learns", "classes and properties first, then facts, after every chat")
	p.Down("")
	p.Box(draw.Store, "Ontology and facts", "their number is written down after each chat")
	p.Down("")
	p.Box(draw.Agent, "Argus answers", "every question once, as on the Ask screen")
	p.Down("")
	p.Box(draw.Agent, "Answer tests", "a model holds each answer against the expected one")
	p.Down("")
	p.Box(draw.People, "Report", "the score, why answers failed, how the ontology grew")
}

// The diagrams of docs/pages/architecture.html: how the code is divided and how the parts work together.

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
		{"search", "words and vectors"}, {"ask", "cited answers"}, {"reasoner", "what follows"}}},
	{"Keep the text", draw.Store, [][2]string{
		{"ingest", "the document layer: files, passages and search over them, without any model"}}},
}

// domains is the map of the code: what is in front, what does the work, and what everything stands on.
func domains() *canvas {
	c := draw.New(960, 790, "The parts of core")
	c.Box(30, 30, 285, 60, draw.Plain, "Workbench", "the web UI")
	c.Box(338, 30, 285, 60, draw.Plain, "Calls over gRPC or JSON", "for programs")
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
	{"Search", "Postgres with pgvector", "in memory", "search.Index"},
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
	route := c.Box(480, 72, 190, 80, draw.Plain, "Route", "Which registered model takes the step?")
	after := c.Box(260, 180, 200, 80, draw.Plain, "After", "Note the cost, send telemetry")
	retry := c.Box(480, 180, 190, 80, draw.Plain, "On an error", "Try again, then the next provider")
	c.Arrow("", pt{X: 200, Y: 140}, pt{X: 225, Y: 140}, pt{X: 225, Y: 112}, before.Left(0))
	c.Arrow("", after.Left(0), pt{X: 225, Y: 220}, pt{X: 225, Y: 186}, pt{X: 200, Y: 186})
	c.Across("", before.Right(0), route.X)
	c.Down("", retry.Top(0), route.Y+route.H)
	for i, p := range []string{"Anthropic, key 1", "Anthropic, key 2", "OpenRouter", "Your own"} {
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

// registered are three providers as people register them: two of one kind, and one of their own.
var registered = [][5]string{
	{"team", "Anthropic, key 1", "1,000 requests a minute", "claude-haiku-5-5", "claude-opus-5-6"},
	{"long-runs", "Anthropic, key 2", "50 requests a minute", "claude-opus-5-6, effort high", ""},
	{"our-server", "speaks as OpenAI does", "no limit", "my-model", ""},
}

// providersNote says what is counted for each of them.
const providersNote = "Limits, a pause after a refusal and what was spent are counted for each one."

// providersOf shows the providers that stand behind the one gateway, each with its key, limits and models.
func providersOf() *canvas {
	c := draw.New(960, 420, "One gateway, and the providers that people register")
	gate := c.Box(330, 24, 300, 66, draw.Plain, "LLM Gateway", "takes every call to a model")
	for i, p := range registered {
		x := 30 + float64(i)*310
		c.Area(x, 150, 280, 210, p[0])
		c.Box(x+20, 190, 240, 66, draw.Source, p[1], p[2])
		if p[4] == "" {
			c.Box(x+20, 274, 240, 66, draw.Agent, p[3])
		} else {
			c.Box(x+20, 270, 240, 34, draw.Agent, p[3])
			c.Box(x+20, 312, 240, 34, draw.Agent, p[4])
		}
	}
	c.Down("", gate.Bottom(0), 150)
	c.Arrow("", gate.Left(0), pt{X: 170, Y: gate.Y + gate.H/2}, pt{X: 170, Y: 150})
	c.Arrow("", gate.Right(0), pt{X: 790, Y: gate.Y + gate.H/2}, pt{X: 790, Y: 150})
	c.Note(30, 386, 900, draw.Body, providersNote)
	return c
}

// providersOfPhone is providersOf for a phone.
func providersOfPhone(p *phone) {
	p.Box(draw.Plain, "LLM Gateway", "takes every call to a model")
	p.Down("")
	for _, r := range registered {
		p.Area(r[0], func() {
			p.Box(draw.Source, r[1], r[2])
			p.Box(draw.Agent, "Models", r[3], r[4])
		})
	}
	p.Say(draw.Body, providersNote)
}

// modelChoice shows how a model that a person chose on a screen gets to the step.
func modelChoice() *canvas {
	c := draw.New(960, 330, "A person chooses the model for a step")
	list := c.Box(30, 40, 240, 90, draw.Store, "What is on offer",
		"The registered models of the providers that can take the step")
	pick := c.Box(360, 40, 240, 90, draw.People, "The picker on a screen", "Name and price, the standard first")
	call := c.Box(690, 40, 240, 90, draw.Agent, "The call", "Carries the choice for its steps, and no other call does")
	c.Across("", list.Right(0), pick.X)
	c.Across("", pick.Right(0), call.X)
	check := c.Box(690, 200, 240, 90, draw.Plain, "Is it on offer?", "If not, it takes the right to manage settings")
	same := c.Box(360, 200, 240, 90, draw.Plain, "The same gateway", "Budget, limits and the key of the workspace hold")
	said := c.Box(30, 200, 240, 90, draw.Source, "The answer", "Says which model wrote it")
	c.Down("", call.Bottom(0), check.Y)
	c.Across("", check.Left(0), same.X+same.W)
	c.Across("", same.Left(0), said.X+said.W)
	return c
}

// modelChoicePhone is modelChoice for a phone.
func modelChoicePhone(p *phone) {
	p.Narrow()
	p.Box(draw.Store, "What is on offer", "The registered models of the providers that can take the step")
	p.Down("")
	p.Box(draw.People, "The picker on a screen", "Name and price, the standard first")
	p.Down("")
	p.Box(draw.Agent, "The call", "Carries the choice for its steps, and no other call does")
	p.Down("")
	p.Box(draw.Plain, "Is it on offer?", "If not, it takes the right to manage settings")
	p.Down("")
	p.Box(draw.Plain, "The same gateway", "Budget, limits and the key of the workspace hold")
	p.Down("")
	p.Box(draw.Source, "The answer", "Says which model wrote it")
}

// adapters are what a host may put under core.
var adapters = [][2]string{
	{"Search", "Postgres, or memory"},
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
	c.Area(270, 30, 668, 288, "Docker on your machine")
	argus := c.Box(294, 134, 200, 76, draw.Agent, "Argus", "one program, port 8080")
	c.Area(614, 66, 308, 234, "Postgres")
	pg := c.Box(630, 108, 276, 76, draw.Store, "Your data", "everything, and every earlier version of it")
	ix := c.Box(630, 204, 276, 76, draw.Store, "Search index", "a copy, built again when it is gone")
	c.Across("", you.Right(0), argus.X)
	c.Arrow("", argus.Right(-15), pt{X: 562, Y: 157}, pt{X: 562, Y: 146}, pt{X: pg.X, Y: 146})
	c.Arrow("", argus.Right(15), pt{X: 562, Y: 187}, pt{X: 562, Y: 242}, pt{X: ix.X, Y: 242})
	return c
}

// oneMachinePhone is oneMachine for a phone.
func oneMachinePhone(p *phone) {
	p.Box(draw.People, "You", "a browser, or an agent")
	p.Down("")
	p.Area("Docker on your machine", func() {
		p.Box(draw.Agent, "Argus", "one program, port 8080")
		p.Down("")
		p.Area("Postgres", func() {
			p.Box(draw.Store, "Your data", "everything, and every earlier version of it")
			p.Box(draw.Store, "Search index", "a copy, built again when it is gone")
		})
	})
}

// searchPlaces are where the search index can be: the setting, the place, and when one wants it.
var searchPlaces = [3][3]string{
	{"database://", "In the database of Argus", "The standard. One thing to run and to back up."},
	{"postgres://...", "In another Postgres", "Search has a machine of its own, and several Argus can share it."},
	{"memory://", "In the process", "No extension needed. Built again at every start."},
}

// searchLives shows the three places for the search index.
func searchLives() *canvas {
	c := draw.New(960, 330, "Where the search index can be")
	argus := c.Box(330, 30, 300, 62, draw.Agent, "Argus", "search_url says which one")
	for i, p := range searchPlaces {
		x := 30 + float64(i)*310
		at := c.Box(x, 160, 280, 130, draw.Store, p[1], p[0], p[2])
		c.Arrow("", pt{X: 380 + float64(i)*100, Y: argus.Y + argus.H}, pt{X: 380 + float64(i)*100, Y: 126},
			pt{X: at.X + 140, Y: 126}, pt{X: at.X + 140, Y: at.Y})
	}
	return c
}

// searchLivesPhone is searchLives for a phone.
func searchLivesPhone(p *phone) {
	p.Box(draw.Agent, "Argus", "search_url says which one")
	p.Down("")
	for _, at := range searchPlaces {
		p.Box(draw.Store, at[1], at[0], at[2])
	}
}

// searchWays are the two ways a question is ranked, step by step.
var searchWays = [2]struct {
	label string
	steps [][2]string
}{
	{"By words", [][2]string{{"Fold", "case, accents, slips"}, {"Weigh", "a rare word counts more"},
		{"Find", "the rarest words first"}, {"Score", "BM25, names, phrases"}}},
	{"By meaning", [][2]string{{"Embed", "the question as a vector"}, {"Filter", "few left: compare all"},
		{"Find", "the nearest, by HNSW"}, {"Score", "cosine above 0.15"}}},
}

// searchRanks shows how the index ranks by words and by vectors.
func searchRanks() *canvas {
	c := draw.New(1120, 360, "How the search index ranks")
	ask := c.Box(20, 149, 120, 62, draw.People, "Question")
	out := c.Box(980, 149, 120, 62, draw.Agent, "Fused", "best of both")
	for i, w := range searchWays {
		y := 30 + float64(i)*160
		c.Area(180, y, 760, 140, w.label)
		from := ask.Right(float64(i)*24 - 12)
		var last draw.Rect
		for j, s := range w.steps {
			b := c.Box(196+float64(j)*184, y+44, 176, 76, draw.Store, s[0], s[1])
			if j > 0 {
				c.Across("", last.Right(0), b.X)
			} else {
				c.Arrow("", from, pt{X: 160, Y: from.Y}, pt{X: 160, Y: y + 82}, pt{X: b.X, Y: y + 82})
			}
			last = b
		}
		c.Arrow("", last.Right(0), pt{X: 960, Y: y + 82}, pt{X: 960, Y: 168 + float64(i)*24},
			pt{X: out.X, Y: 168 + float64(i)*24})
	}
	return c
}

// searchRanksPhone is searchRanks for a phone.
func searchRanksPhone(p *phone) {
	p.Box(draw.People, "Question")
	p.Down("")
	for _, w := range searchWays {
		p.Area(w.label, func() { p.Card(draw.Store, "", w.steps...) })
	}
	p.Down("")
	p.Box(draw.Agent, "Fused", "best of both")
}

// domainsPhone is domains for a phone.
func domainsPhone(p *phone) {
	p.Card(draw.Plain, "", [2]string{"Workbench", "the web UI"}, [2]string{"Calls over gRPC or JSON", "for programs"},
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
		p.Box(draw.Plain, "Route", "Which registered model takes the step?")
		p.Down("")
		p.Pair(draw.Plain, []string{"Anthropic, key 1"}, []string{"Anthropic, key 2"})
		p.Pair(draw.Plain, []string{"OpenRouter"}, []string{"Your own"})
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

// The drawings of docs/pages/workbench.html: what a clone holds and how it is made.

// learnings are the three facts of the example, with the day each was learned.
var learnings = [][2]string{
	{"1 October", "Globex uses Slack"},
	{"3 November", "Acme is on Scale"},
	{"5 December", "Globex uses Teams"},
}

// cloneMoments sets one namespace on a line of time, with a clone from each of two moments.
func cloneMoments() *canvas {
	c := draw.New(960, 440, "Two clones of one namespace, each from its own moment")
	c.Text(30, 48, draw.Heading, "support, the namespace you are in")
	const line = 156.0
	for i, e := range learnings {
		x := 30 + float64(i)*315
		c.Box(x, 66, 230, 58, draw.Store, e[1], "learned on "+e[0])
		c.Rule(pt{X: x + 115, Y: 124}, pt{X: x + 115, Y: line})
		c.Dot(pt{X: x + 115, Y: line}, draw.Store)
	}
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	c.Down("15 October", pt{X: 303, Y: line}, 230)
	c.Down("30 November", pt{X: 618, Y: line}, 230)
	c.Box(30, 230, 315, 96, draw.Store, "support-october", "Globex uses Slack")
	c.Box(375, 230, 325, 96, draw.Store, "support-november", "Globex uses Slack", "Acme is on Scale")
	c.Note(730, 252, 200, draw.Body, "Neither clone knows about Teams. That was learned later.")
	c.Box(30, 354, 900, 58, draw.Plain, "From here on they change apart",
		"An edit or a deletion in one namespace never reaches another.")
	return c
}

// cloneSteps follows the background job of one clone.
func cloneSteps() *canvas {
	c := draw.New(960, 400, "What happens after you ask for a clone")
	ask := c.Box(30, 86, 150, 96, draw.People, "You", "name the clones and their moments")
	c.Area(220, 30, 500, 212, "One background job per clone")
	docs := c.Box(240, 86, 140, 96, draw.Agent, "1. Documents", "sources and their text")
	know := c.Box(400, 86, 140, 96, draw.Agent, "2. Knowledge", "ontology, facts, reviews")
	find := c.Box(560, 86, 140, 96, draw.Agent, "3. Search", "indexed anew")
	c.Center(470, 218, draw.Small, "The clone says cloning until all three are done")
	ready := c.Box(770, 86, 160, 96, draw.Store, "Ready", "open it from the namespace menu")
	c.Across("", ask.Right(0), docs.X)
	c.Across("", docs.Right(0), know.X)
	c.Across("", know.Right(0), find.X)
	c.Across("", find.Right(0), ready.X)
	failed := c.Box(770, 290, 160, 80, draw.Quiet, "Failed", "start it again under the same name")
	c.Dashed("a step keeps failing", pt{X: 470, Y: 242}, pt{X: 470, Y: 330}, failed.Left(0))
	return c
}

// cloneMomentsPhone is cloneMoments for a phone. Time runs downwards.
func cloneMomentsPhone(p *phone) {
	p.Say(draw.Heading, "support, the namespace you are in")
	learned := func(e [2]string) { p.Box(draw.Store, e[1], "learned on "+e[0]) }
	learned(learnings[0])
	p.Down("15 October")
	p.Area("A clone", func() { p.Box(draw.Store, "support-october", "Globex uses Slack") })
	p.Skip()
	learned(learnings[1])
	p.Down("30 November")
	p.Area("A clone", func() { p.Box(draw.Store, "support-november", "Globex uses Slack", "Acme is on Scale") })
	p.Skip()
	learned(learnings[2])
	p.Say(draw.Body, "Neither clone knows about Teams. That was learned later.")
	p.Box(draw.Plain, "From here on they change apart",
		"An edit or a deletion in one namespace never reaches another.")
}

// cloneStepsPhone is cloneSteps for a phone.
func cloneStepsPhone(p *phone) {
	p.Box(draw.People, "You", "name the clones and their moments")
	p.Down("")
	p.Area("One background job per clone", func() {
		p.Box(draw.Agent, "1. Documents", "sources and their text")
		p.Down("")
		p.Box(draw.Agent, "2. Knowledge", "ontology, facts, reviews")
		p.Down("")
		p.Box(draw.Agent, "3. Search", "indexed anew")
		p.Say(draw.Small, "The clone says cloning until all three are done")
	})
	p.Branch(func() {
		p.Box(draw.Store, "Ready", "open it from the namespace menu")
		p.Box(draw.Quiet, "Failed", "A step keeps failing: start it again under the same name")
	})
}

// The drawings of docs/pages/pipeline.html: which screen shows which part, how a search loses and keeps results, and
// how two presets are compared.

// pipelineParts are the three parts of the pipeline, the stages of each, and the screens that show them at work.
var pipelineParts = []struct{ name, stages, asks, screens string }{
	{"Documents come in", "Read, extract, verify, ontology, map, tidy, index", "What did it do with this document?",
		"Explain a document, From words to ontology, Same or different"},
	{"Groups", "Groups, subjects, themes", "What belongs together?",
		"Groups of documents, From few to many, Inside a group, Subjects"},
	{"Questions are answered", "Question, words, meaning, graph, rank, rerank, answer", "Why did it answer that?",
		"Explain a question, Graph walk"},
}

// pipelineOver are the screens about all parts at once.
var pipelineOver = [][2]string{{"Models for each step", "who does the work"}, {"Presets", "all settings under a name"},
	{"Compare presets", "which settings find more"}}

// pipelineScreens shows each part of the pipeline with the question it raises and the screens that answer it.
func pipelineScreens() *canvas {
	c := draw.New(960, 480, "Each part of the pipeline has screens that show it at work")
	c.Text(30, 40, draw.Heading, "The stages")
	c.Text(352, 40, draw.Heading, "You wonder")
	c.Text(630, 40, draw.Heading, "You open")
	for i, p := range pipelineParts {
		y := 58 + float64(i)*108
		a := c.Box(30, y, 280, 90, draw.Agent, p.name, p.stages)
		b := c.Box(352, y+10, 236, 70, draw.People, p.asks)
		d := c.Box(630, y, 300, 90, draw.Store, p.screens)
		c.Across("", a.Right(0), b.X)
		c.Across("", b.Right(0), d.X)
	}
	for i, o := range pipelineOver {
		c.Box(30+float64(i)*306, 396, 288, 64, draw.Plain, o[0], o[1])
	}
	return c
}

// pipelineScreensPhone is pipelineScreens for a phone.
func pipelineScreensPhone(p *phone) {
	p.Say(draw.Small, "The stages, what you wonder, and what you open.")
	for _, x := range pipelineParts {
		p.Skip()
		p.Box(draw.Agent, x.name, x.stages)
		p.Down("")
		p.Box(draw.People, x.asks)
		p.Down("")
		p.Box(draw.Store, x.screens)
	}
	p.Skip()
	for _, o := range pipelineOver {
		p.Box(draw.Plain, o[0], o[1])
	}
}

// funnelSteps are the steps of a search, how wide the funnel is there, and the place of the right source.
var funnelSteps = []struct {
	name, holds, place string
	wide               float64
}{
	{"Found", "124 by words, 87 by vectors, 51 in the graph", "48 by words", 560},
	{"Joined", "One list of 154, each thing once", "74", 420},
	{"Put in order", "The reranker reads them once more", "2", 300},
	{"Given to the answer", "The best 25", "2", 130},
}

const funnelTold = "With fewer results from each method the source is lost at the first step. " +
	"No later step brings it back."

// explainFunnel shows a search that narrows down, and where the right source stands at each step.
func explainFunnel() *canvas {
	c := draw.New(960, 430, "A search narrows down, and the right source moves through it")
	c.Text(190, 40, draw.Heading, "What it keeps")
	c.Text(776, 40, draw.Heading, "Place of the source")
	for i, s := range funnelSteps {
		y := 58 + float64(i)*78
		c.Text(30, y+34, draw.Strong, s.name)
		c.Box(470-s.wide/2, y, s.wide, 56, draw.Agent, s.holds)
		c.Box(776, y+6, 154, 44, draw.Store, s.place)
	}
	c.Note(30, 396, 900, draw.Body, funnelTold)
	return c
}

// explainFunnelPhone is explainFunnel for a phone.
func explainFunnelPhone(p *phone) {
	for i, s := range funnelSteps {
		if i > 0 {
			p.Down("")
		}
		p.Card(draw.Agent, s.name, [2]string{"What it keeps", s.holds}, [2]string{"Place of the source", s.place})
	}
	p.Say(draw.Body, funnelTold)
}

// presetEnds are what comes out of comparing two presets.
var presetEnds = []string{"Better", "As before", "Worse"}

const (
	presetAsk  = "Your questions"
	presetKnow = "each with the words of its source"
	presetPut  = "Load B"
	presetUndo = "one more version, undo takes it back"
)

// presetTrial shows one set of questions searched with two presets, and what follows from it.
func presetTrial() *canvas {
	c := draw.New(960, 300, "Two presets search the same questions, and the place of each source is compared")
	q := c.Box(30, 105, 210, 90, draw.Source, presetAsk, presetKnow)
	a := c.Box(300, 40, 190, 76, draw.Agent, "Preset A", "as it is now")
	b := c.Box(300, 184, 190, 76, draw.Agent, "Preset B", "what you try")
	c.Arrow("", q.Right(0), pt{X: 270, Y: 150}, pt{X: 270, Y: 78}, a.Left(0))
	c.Arrow("", q.Right(0), pt{X: 270, Y: 150}, pt{X: 270, Y: 222}, b.Left(0))
	c.Area(556, 36, 158, 228, "")
	for i, e := range presetEnds {
		c.Box(570, 52+float64(i)*70, 130, 54, draw.Plain, e)
	}
	c.Across("", a.Right(0), 556)
	c.Across("", b.Right(0), 556)
	c.Across("", pt{X: 714, Y: 150}, 750)
	c.Box(750, 105, 180, 90, draw.Store, presetPut, presetUndo)
	return c
}

// presetTrialPhone is presetTrial for a phone.
func presetTrialPhone(p *phone) {
	p.Box(draw.Source, presetAsk, presetKnow)
	p.Down("")
	p.Pair(draw.Agent, []string{"Preset A", "as it is now"}, []string{"Preset B", "what you try"})
	p.Down("")
	for _, e := range presetEnds {
		p.Box(draw.Plain, e)
	}
	p.Down("")
	p.Box(draw.Store, presetPut, presetUndo)
}

// The drawings of docs/pages/clusters.html: the two levels, what the measures say, what pinning does, and what a
// language model adds.

const (
	clusterDiffer = "[…] stands where the documents of a pattern differ. " +
		"A document that is like no other stays on its own."
	clusterWrites = "Moving the settings writes nothing to the graph. Only a pin does, and it can be taken back."
)

// clusterEvents are documents of the example, with the pattern of each.
var clusterEvents = []struct {
	docs    [2]string
	pattern string
}{
	{[2]string{"Access denied for user amara", "Access denied for user bruno"}, "Access denied for user […]"},
	{[2]string{"chen was locked out for 15 minutes", "emil was locked out for 30 minutes"},
		"[…] was locked out for […] minutes"},
	{[2]string{"edge-1 blocked a scan of 60 ports", "edge-3 blocked a scan of 220 ports"},
		"[…] blocked a scan of […] ports"},
}

// clusterTopics are the topics of the example, and what each holds.
var clusterTopics = [2][2]string{{"Sign-in", "2 patterns"}, {"Network", "1 pattern"}}

// clusterLevels goes from documents to patterns to topics.
func clusterLevels() *canvas {
	c := draw.New(960, 460, "Documents with the same wording form a pattern, and those with the same meaning a topic")
	c.Text(30, 44, draw.Heading, "Documents")
	c.Text(390, 44, draw.Heading, "Patterns, the same wording")
	c.Text(716, 44, draw.Heading, "Topics, the same meaning")
	var to []draw.Rect
	for i, e := range clusterEvents {
		y := 62 + float64(i)*110
		p := c.Box(390, y+16, 260, 60, draw.Agent, e.pattern)
		for j, d := range e.docs {
			b := c.Box(30, y+float64(j)*48, 310, 42, draw.Source, d)
			c.Rule(b.Right(0), p.Left(-10+float64(j)*20))
		}
		to = append(to, p)
	}
	one := c.Box(720, 112, 210, 80, draw.Store, clusterTopics[0][0], clusterTopics[0][1])
	two := c.Box(720, 288, 210, 80, draw.Store, clusterTopics[1][0], clusterTopics[1][1])
	c.Rule(to[0].Right(0), one.Left(-14))
	c.Rule(to[1].Right(0), one.Left(14))
	c.Rule(to[2].Right(0), two.Left(0))
	c.Box(30, 396, 900, 42, draw.Plain, clusterDiffer)
	return c
}

// clusterLevelsPhone is clusterLevels for a phone.
func clusterLevelsPhone(p *phone) {
	p.Say(draw.Small, "Documents with the same wording form patterns, and patterns with the same meaning topics.")
	event := func(i int) {
		e := clusterEvents[i]
		p.Box(draw.Source, e.docs[0])
		p.Box(draw.Source, e.docs[1])
		p.Down("")
		p.Box(draw.Agent, e.pattern)
	}
	p.Area(clusterTopics[0][0]+", "+clusterTopics[0][1], func() {
		event(0)
		p.Skip()
		event(1)
	})
	p.Area(clusterTopics[1][0]+", "+clusterTopics[1][1], func() { event(2) })
	p.Box(draw.Plain, clusterDiffer)
}

// clusterSources are what topics can come from: the name, and what a topic is then.
var clusterSources = [5][3]string{
	{"Subjects", "A subject of your taxonomy", "From one level of its tree"},
	{"Meaning", "About the same thing", "Argus finds it with an embedding model"},
	{"Shared words", "The same telling words", "Argus finds it without a model"},
	{"A field", "One value of the field", "Such as severity high"},
	{"Labels", "A label from a language model", "By your own criterion, when you start it"},
}

const (
	clusterSame = "Patterns, pictures and measures work the same for all of them"
	clusterInto = "Look inside one subject or value, and choose again for its documents alone"
)

// clusterFrom shows the things that topics can come from, and what is the same for all.
func clusterFrom() *canvas {
	c := draw.New(960, 502, "Topics come from subjects, meaning, words, a field or labels, and all else is the same")
	c.Text(30, 44, draw.Heading, "Topics come from")
	c.Text(300, 44, draw.Heading, "A topic is then")
	for i, s := range clusterSources {
		y := 62 + float64(i)*72
		b := c.Box(30, y, 200, 56, draw.Source, s[0])
		t := c.Box(300, y, 340, 56, draw.Store, s[1], s[2])
		c.Arrow("", b.Right(0), t.Left(0))
		c.Rule(t.Right(0), pt{X: 700, Y: 234})
	}
	c.Box(700, 166, 230, 136, draw.Agent, clusterSame)
	c.Box(30, 438, 900, 42, draw.Plain, clusterInto)
	return c
}

// clusterFromPhone is clusterFrom for a phone.
func clusterFromPhone(p *phone) {
	p.Say(draw.Small, "Topics come from one of these. A topic is then what stands below it.")
	for _, s := range clusterSources {
		p.Box(draw.Source, s[0])
		p.Down("")
		p.Box(draw.Store, s[1], s[2])
		p.Skip()
	}
	p.Box(draw.Agent, clusterSame)
	p.Box(draw.Plain, clusterInto)
}

// The words of the drawing of labels.
var (
	clusterAsk   = [2]string{"You say what to label by", "“root cause”, and the most calls"}
	clusterDraft = [2]string{"Propose labels", "from a sample, one call"}
	clusterSort  = [2]string{"Label 15 texts in a call", "with one there is, a new one or none"}
	clusterTidy  = [2]string{"Put the same together", "at the end, one call"}
	clusterPool  = [3]string{"The list of labels", "Expired token, full disk", "it grows as the model reads"}
	clusterUse   = [2]string{"Topics", "with patterns and pictures"}
)

const clusterStops = "It stops at the most calls you allow and keeps what it has. New documents wait until you go on."

// clusterLabels follows the documents from a criterion to labels.
func clusterLabels() *canvas {
	c := draw.New(960, 400, "A language model labels the documents a few at a time, from a list that grows")
	you := c.Box(30, 147, 220, 78, draw.People, clusterAsk[0], clusterAsk[1])
	first := c.Box(310, 40, 280, 66, draw.Agent, clusterDraft[0], clusterDraft[1])
	each := c.Box(310, 153, 280, 66, draw.Agent, clusterSort[0], clusterSort[1])
	last := c.Box(310, 266, 280, 66, draw.Agent, clusterTidy[0], clusterTidy[1])
	pool := c.Box(680, 40, 250, 179, draw.Store, clusterPool[0], clusterPool[1], clusterPool[2])
	use := c.Box(680, 266, 250, 66, draw.Store, clusterUse[0], clusterUse[1])
	c.Arrow("", you.Right(-20), pt{X: 280, Y: you.Right(-20).Y}, pt{X: 280, Y: first.Left(0).Y}, first.Left(0))
	c.Across("", first.Right(0), pool.X)
	c.Across("", each.Right(-14), pool.X)
	c.Arrow("", pt{X: pool.X, Y: each.Right(14).Y}, each.Right(14))
	c.Down("", pt{X: 450, Y: first.Y + first.H}, each.Y)
	c.Down("", pt{X: 450, Y: each.Y + each.H}, last.Y)
	c.Across("", last.Right(0), use.X)
	c.Box(30, 350, 900, 38, draw.Plain, clusterStops)
	return c
}

// clusterLabelsPhone is clusterLabels for a phone.
func clusterLabelsPhone(p *phone) {
	p.Box(draw.People, clusterAsk[0], clusterAsk[1])
	p.Down("")
	p.Box(draw.Agent, clusterDraft[0], clusterDraft[1])
	p.Down("")
	p.Box(draw.Agent, clusterSort[0], clusterSort[1])
	p.Box(draw.Store, clusterPool[0], clusterPool[1], clusterPool[2])
	p.Down("")
	p.Box(draw.Agent, clusterTidy[0], clusterTidy[1])
	p.Down("")
	p.Box(draw.Store, clusterUse[0], clusterUse[1])
	p.Box(draw.Plain, clusterStops)
}

// clusterMeasure is a measure: its name, what it is, and what is good.
var clusterMeasure = [3][3]string{
	{"Spread inside", "From the centre to the documents, on average", "Lower is tighter"},
	{"Gap to the nearest", "From the centre to the centre of the nearest other cluster", "Higher is further apart"},
	{"Separation", "How much closer the documents are to their own cluster than to the nearest other one",
		"Near 1 is clear, near 0 is on the border"},
}

// clusterDots are the documents of a drawn cluster, around its centre.
var clusterDots = []pt{{X: -46, Y: -30}, {X: 30, Y: -48}, {X: 52, Y: 16},
	{X: -20, Y: 50}, {X: -58, Y: 20}, {X: 14, Y: -20}}

// clusterMeasures draws two clusters and explains the three numbers beside them.
func clusterMeasures() *canvas {
	c := draw.New(960, 372, "What the three numbers of a cluster say")
	a, b := pt{X: 130, Y: 150}, pt{X: 390, Y: 150}
	for _, d := range clusterDots {
		c.Rule(a, pt{X: a.X + d.X, Y: a.Y + d.Y})
	}
	c.Dashed("", pt{X: a.X + 66, Y: a.Y}, pt{X: b.X - 14, Y: b.Y})
	for i, at := range []pt{a, b} {
		for _, d := range clusterDots {
			c.Dot(pt{X: at.X + d.X, Y: at.Y + d.Y}, []draw.Tone{draw.Source, draw.Plain}[i])
		}
		c.Dot(at, draw.Agent)
	}
	c.Center(a.X, 250, draw.Strong, "This cluster")
	c.Center(b.X, 250, draw.Strong, "The nearest other")
	c.Center(260, 290, draw.Small, "Dots are documents. The blue one in the middle is the centre.")
	for i, m := range clusterMeasure {
		c.Box(520, 30+float64(i)*108, 410, 98, draw.Agent, m[0], m[1], m[2])
	}
	return c
}

// clusterMeasuresPhone is clusterMeasures for a phone.
func clusterMeasuresPhone(p *phone) {
	p.Box(draw.Plain, "This cluster", "Dots are documents. The blue one in the middle is the centre.")
	p.Down("compared with")
	p.Box(draw.Plain, "The nearest other")
	p.Skip()
	for _, m := range clusterMeasure {
		p.Box(draw.Agent, m[0], m[1], m[2])
	}
}

// clusterPin shows a pinned cluster in the graph, and what happens to a new document.
func clusterPin() *canvas {
	c := draw.New(960, 430, "A pinned cluster is an entity of the graph, and new documents that fit are added")
	you := c.Box(30, 60, 180, 84, draw.People, "You pin a pattern", "and give it a name")
	c.Area(270, 30, 660, 222, "The graph")
	entity := c.Box(290, 74, 270, 84, draw.Store, "Locked out after wrong passwords", "a Pattern")
	c.Across("", you.Right(7), entity.X)
	topic := c.Box(740, 74, 170, 70, draw.Store, "Sign-in", "a Topic")
	c.Across("part of topic", pt{X: 560, Y: 109}, topic.X)
	c.Box(740, 160, 170, 78, draw.Store, "Globex", "named in its documents")
	c.Arrow("follows pattern", pt{X: 740, Y: 195}, pt{X: 425, Y: 195}, entity.Bottom(0))
	fresh := c.Box(30, 280, 180, 78, draw.Source, "A new document")
	fits := c.Box(290, 280, 270, 78, draw.Agent, "Does it fit?", "as close as the first ones were")
	c.Across("", fresh.Right(0), fits.X)
	in := c.Box(740, 280, 170, 78, draw.Store, "Added", "as evidence of the entity")
	c.Across("yes", fits.Right(0), in.X)
	c.Box(30, 376, 900, 40, draw.Plain, clusterWrites)
	return c
}

// clusterPinPhone is clusterPin for a phone.
func clusterPinPhone(p *phone) {
	p.Box(draw.People, "You pin a pattern", "and give it a name")
	p.Down("")
	p.Area("The graph", func() {
		p.Box(draw.Store, "Globex", "named in its documents")
		p.Down("follows pattern")
		p.Box(draw.Store, "Locked out after wrong passwords", "a Pattern")
		p.Down("part of topic")
		p.Box(draw.Store, "Sign-in", "a Topic")
	})
	p.Skip()
	p.Box(draw.Source, "A new document")
	p.Down("")
	p.Box(draw.Agent, "Does it fit?", "as close as the first ones were")
	p.Down("yes")
	p.Box(draw.Store, "Added", "as evidence of the entity")
	p.Box(draw.Plain, clusterWrites)
}

// clusterNamed is what happens to a topic when a language model names it: what the model sees and what it writes.
var clusterNamed = [3][3]string{
	{"Rules group", "all documents into topics", "with no language model"},
	{"The model sees", "backup, bucket, nightly", "and the beginnings of 3 documents"},
	{"The model writes", "Nightly backups that stop", "a sentence, and what is the same subject"},
}

const clusterNever = "The model never moves a document. One call names up to 20 topics, however large they are."

// clusterNames shows what a language model adds to the topics.
func clusterNames() *canvas {
	c := draw.New(960, 220, "What a language model adds to topics, when you turn it on")
	var last draw.Rect
	for i, s := range clusterNamed {
		tone := []draw.Tone{draw.Agent, draw.Source, draw.Store}[i]
		b := c.Box(30+float64(i)*320, 40, 260, 96, tone, s[0], s[1], s[2])
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	c.Box(30, 160, 900, 42, draw.Plain, clusterNever)
	return c
}

// clusterNamesPhone is clusterNames for a phone.
func clusterNamesPhone(p *phone) {
	for i, s := range clusterNamed {
		if i > 0 {
			p.Down("")
		}
		p.Box([]draw.Tone{draw.Agent, draw.Source, draw.Store}[i], s[0], s[1], s[2])
	}
	p.Box(draw.Plain, clusterNever)
}

// clusterFact is how one reading of a pattern becomes facts: three documents, the fields, and what each document gives.
var clusterFact = [3][2]string{
	{"User amara is locked for 15 minutes", "amara, 15 minutes"},
	{"User chen is locked for 30 minutes", "chen, 30 minutes"},
	{"User emil is locked for 45 minutes", "emil, 45 minutes"},
}

const clusterFactOnce = "Read once, however many documents there are. " +
	"New documents of the pattern give their facts too."

// clusterFacts shows that a pattern is read once and gives the facts of all its documents.
func clusterFacts() *canvas {
	c := draw.New(960, 372, "A pattern is read once, and each of its documents gives its own facts")
	c.Area(30, 30, 300, 270, "Documents of the pattern")
	c.Area(660, 30, 270, 270, "Facts in the graph")
	read := c.Box(390, 74, 210, 84, draw.Agent, "Read the pattern", "user and minutes")
	check := c.Box(390, 200, 210, 84, draw.People, "You check the fields", "a thing, and a fact")
	for i, f := range clusterFact {
		y := 74 + float64(i)*73
		c.Box(46, y, 268, 60, draw.Source, f[0])
		c.Box(676, y, 238, 60, draw.Store, f[1])
	}
	c.Across("", pt{X: 330, Y: 116}, read.X)
	c.Down("", read.Bottom(0), check.Y)
	c.Across("", check.Right(0), 660)
	c.Box(30, 316, 900, 42, draw.Plain, clusterFactOnce)
	return c
}

// clusterFactsPhone is clusterFacts for a phone.
func clusterFactsPhone(p *phone) {
	p.Area("Documents of the pattern", func() {
		for _, f := range clusterFact {
			p.Box(draw.Source, f[0])
		}
	})
	p.Down("")
	p.Box(draw.Agent, "Read the pattern", "user and minutes")
	p.Down("")
	p.Box(draw.People, "You check the fields", "a thing, and a fact")
	p.Down("")
	p.Area("Facts in the graph", func() {
		for _, f := range clusterFact {
			p.Box(draw.Store, f[1])
		}
	})
	p.Box(draw.Plain, clusterFactOnce)
}

// The drawing of what a schema in Postgres is made of.

// schemaParts are what the store adds to the tables of a domain, with the schemas that have it.
var schemaParts = [][3]string{
	{"kv", "what it remembers", "most schemas"},
	{"versions", "every version of every row", "schemas with a history"},
	{"blobs", "long texts, once each", "documents only"},
}

// schemaTables shows what one schema is made of.
func schemaTables() *canvas {
	c := draw.New(960, 330, "What the schema of one domain is made of")
	c.Area(30, 30, 900, 200, "One schema, such as knowledge")
	c.Box(50, 86, 230, 110, draw.Store, "Its own tables", "facts, entities, evidence", "as they are now")
	for i, p := range schemaParts {
		x := 310 + float64(i)*205
		c.Box(x, 86, 190, 76, draw.Plain, p[0], p[1])
		c.Center(x+95, 188, draw.Small, p[2])
	}
	c.Box(30, 252, 900, 58, draw.Quiet, "Row-level security",
		"Postgres shows a request the rows of its own workspace and namespace only.")
	return c
}

// schemaTablesPhone is schemaTables for a phone.
func schemaTablesPhone(p *phone) {
	p.Area("One schema, such as knowledge", func() {
		p.Box(draw.Store, "Its own tables", "facts, entities, evidence", "as they are now")
		for _, s := range schemaParts {
			p.Box(draw.Plain, s[0], s[1])
			p.Say(draw.Small, s[2])
		}
	})
	p.Skip()
	p.Box(draw.Quiet, "Row-level security",
		"Postgres shows a request the rows of its own workspace and namespace only.")
}

// The drawings of docs/pages/design.html: which screens serve which job, what a screen is made of, when the workbench
// asks, and how a person works through a list, and how a control without a test is found. The first is in
// docs/pages/workbench.html too.

// screenJobs sorts the screens of the workbench by the job a person came to do.
var screenJobs = []struct {
	job     string
	tone    draw.Tone
	screens [][2]string
}{
	{"Get data in", draw.Source, [][2]string{
		{"Overview", "what to do next"}, {"Sources, Records", "files and their fields"},
		{"Connect an agent", "a name and a token"}, {"Automations", "rules that act"}}},
	{"Check it", draw.People, [][2]string{
		{"Review", "what to check next"}, {"Inbox", "what waits for you"},
		{"Quality", "how far you are"}, {"History", "who changed what"}}},
	{"Find an answer", draw.Agent, [][2]string{
		{"Ask", "in plain words"}, {"Entities, Facts", "every single thing"},
		{"Graph, Timeline", "in pictures"}, {"Clusters, Taxonomies", "groups and subjects"}}},
	{"Shape the ontology", draw.Store, [][2]string{
		{"Map, Glossary", "the kinds and links"}, {"Merge", "two that are one"},
		{"Reasoner", "what follows from it"}, {"Proposals", "talked over first"}}},
	{"Set up the team", draw.Plain, [][2]string{
		{"People", "who looks after what"}, {"Teams and roles", "what each may do"},
		{"Guidance", "what models are told"}, {"Discussions", "what was said"}}},
}

// screens is the map of the workbench.
func screens() *canvas {
	c := draw.New(960, 514, "The screens of the workbench, by the job you came to do")
	for i, g := range screenJobs {
		x := 20 + float64(i)*186
		c.Area(x, 30, 176, 464, g.job)
		for j, s := range g.screens {
			c.Box(x+8, 74+float64(j)*104, 160, 96, g.tone, s[0], s[1])
		}
	}
	return c
}

// screensPhone is screens for a phone.
func screensPhone(p *phone) {
	for _, g := range screenJobs {
		p.Area(g.job, func() { p.Card(g.tone, "", g.screens...) })
	}
}

// layersOfScreen are the parts of a screen from top to bottom.
var layersOfScreen = [][2]string{
	{"Filters and actions", "One row of lists that open. They stay in the address, so a link shows the same screen"},
	{"Content", "A table, a picture or a page. Or it says what is missing and how it gets here"},
}

// screenParts is what every screen is made of.
func screenParts() *canvas {
	c := draw.New(960, 412, "The parts of a screen, from top to bottom")
	c.Box(30, 30, 900, 86, draw.Plain, "Bar", barOfScreen)
	for i, l := range layersOfScreen {
		c.Box(30, 134+float64(i)*98, 560, 80+float64(i)*70, draw.Store, l[0], l[1])
	}
	c.Box(610, 134, 320, 116, draw.Agent, "Pane or drawer", paneOfScreen)
	c.Box(610, 268, 320, 114, draw.People, "Message", "What just happened, with Undo")
	return c
}

// screenPartsPhone is screenParts for a phone.
func screenPartsPhone(p *phone) {
	p.Box(draw.Plain, "Bar", barOfScreen)
	for _, l := range layersOfScreen {
		p.Box(draw.Store, l[0], l[1])
	}
	p.Box(draw.Agent, "Pane or drawer", paneOfScreen)
	p.Box(draw.People, "Message", "What just happened, with Undo")
}

const (
	barOfScreen  = "The menu of all places, the screens of this place, the namespace, search, the day, and you"
	paneOfScreen = "All about the picked row, or the quote it rests on, next to the list"
)

// actOrAsk is the one question that decides whether the workbench asks first.
func actOrAsk() *canvas {
	c := draw.New(960, 270, "Can it be undone? Then act at once. If not, ask first.")
	c.Box(30, 90, 200, 90, draw.People, "You press a button")
	q := c.Box(300, 90, 210, 90, draw.Plain, "Can it be undone?")
	c.Across("", pt{X: 230, Y: 135}, q.X)
	yes := c.Box(640, 30, 290, 90, draw.Agent, "It happens at once", "The message offers Undo for ten seconds")
	no := c.Box(640, 150, 290, 90, draw.Source, "A dialog asks first", "Its button names what will happen")
	c.Arrow("Yes", q.Right(-15), pt{X: 575, Y: 120}, pt{X: 575, Y: 75}, yes.Left(0))
	c.Arrow("No", q.Right(15), pt{X: 575, Y: 150}, pt{X: 575, Y: 195}, no.Left(0))
	return c
}

// actOrAskPhone is actOrAsk for a phone.
func actOrAskPhone(p *phone) {
	p.Box(draw.People, "You press a button")
	p.Down("")
	p.Box(draw.Plain, "Can it be undone?")
	p.Skip()
	p.Area("Yes", func() {
		p.Box(draw.Agent, "It happens at once", "The message offers Undo for ten seconds")
	})
	p.Skip()
	p.Area("No", func() { p.Box(draw.Source, "A dialog asks first", "Its button names what will happen") })
}

// reviewSteps are the steps of checking a list without a mouse.
var reviewSteps = []struct {
	tone       draw.Tone
	name, more string
}{
	{draw.Source, "Read", "The fact, its quote and why it is shown"},
	{draw.People, "Decide", "a accepts, x rejects"},
	{draw.Store, "It is saved", "u or Undo takes it back"},
	{draw.Agent, "The next one", "is the current one already"},
}

// reviewFlow is how a person works through a list.
func reviewFlow() *canvas {
	c := draw.New(960, 216, "Working through a list: read, decide, saved, next")
	var last draw.Rect
	for i, s := range reviewSteps {
		b := c.Box(30+float64(i)*234, 30, 198, 100, s.tone, s.name, s.more)
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	c.Arrow("", last.Bottom(0), pt{X: 831, Y: 180}, pt{X: 129, Y: 180}, pt{X: 129, Y: 130})
	return c
}

// reviewFlowPhone is reviewFlow for a phone.
func reviewFlowPhone(p *phone) {
	for i, s := range reviewSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.more)
	}
}

// coverSteps are how a control without a test is found.
var coverSteps = []struct {
	tone       draw.Tone
	name, more string
}{
	{draw.Source, "Every control", "Each button, field, link and key in the source"},
	{draw.Store, "A copy that tells", "Each control reports when it is used"},
	{draw.People, "The suites use it", "They click, type and drag as a person does"},
	{draw.Agent, "What is left", "A control nobody used fails the run"},
}

// uiCover is how the browser suites are held to using every control.
func uiCover() *canvas {
	c := draw.New(960, 170, "A new control without a test fails the run")
	var last draw.Rect
	for i, s := range coverSteps {
		b := c.Box(30+float64(i)*234, 30, 198, 110, s.tone, s.name, s.more)
		if i > 0 {
			c.Across("", last.Right(0), b.X)
		}
		last = b
	}
	return c
}

// uiCoverPhone is uiCover for a phone.
func uiCoverPhone(p *phone) {
	for i, s := range coverSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.more)
	}
}

// The diagrams of docs/pages/entries.html: how a large body of dated entries comes in, holds and is asked.

// entriesLoad follows the entries from the system that has them to the facts.
func entriesLoad() *canvas {
	c := draw.New(960, 350, "How entries come in: your code fetches, argus load stores and reads")
	fetch := c.Box(30, 40, 200, 110, draw.Source, "Your fetch code",
		"calls your APIs and prints one entry a line, in any language")
	store := c.Box(280, 40, 200, 110, draw.Agent, "1. Store", "many at once, without a model")
	follow := c.Box(530, 40, 180, 110, draw.Agent, "2. Cancel", "windows and cancellations take effect")
	read := c.Box(760, 40, 170, 110, draw.Agent, "3. Read", "a model reads each entry, oldest first")
	c.Across("", fetch.Right(0), store.X)
	c.Across("", store.Right(0), follow.X)
	c.Across("", follow.Right(0), read.X)
	docs := c.Box(280, 220, 430, 76, draw.Store, "Entries", "text, people, tags, when each one holds")
	facts := c.Box(760, 220, 170, 76, draw.Store, "Facts", "each with its period and quote")
	c.Down("", pt{X: 380, Y: 150}, docs.Y)
	c.Down("", pt{X: 620, Y: 150}, docs.Y)
	c.Down("", pt{X: 845, Y: 150}, facts.Y)
	c.Text(30, 330, draw.Small, "Stop it at any time. The next load goes on where this one stopped.")
	return c
}

// entriesLoadPhone is entriesLoad for a phone.
func entriesLoadPhone(p *phone) {
	p.Box(draw.Source, "Your fetch code",
		"calls your APIs and prints one entry a line, in any language")
	p.Down("")
	p.Box(draw.Agent, "1. Store", "many at once, without a model")
	p.Down("")
	p.Box(draw.Agent, "2. Cancel", "windows and cancellations take effect")
	p.Down("")
	p.Box(draw.Store, "Entries", "text, people, tags, when each one holds")
	p.Down("")
	p.Box(draw.Agent, "3. Read", "a model reads each entry, oldest first")
	p.Down("")
	p.Box(draw.Store, "Facts", "each with its period and quote")
	p.Say(draw.Small, "Stop it at any time. The next load goes on where this one stopped.")
}

// entriesWindows draws the three ways in which an entry stops holding, on one time axis.
func entriesWindows() *canvas {
	c := draw.New(960, 400, "Three ways an entry stops holding: its own end, a later entry, or being taken back")
	const left, month = 230, 100.0
	for i, m := range months {
		x := left + float64(i)*month
		c.Text(x+6, 42, draw.Small, m)
		c.Rule(pt{X: x, Y: 30}, pt{X: x, Y: 246})
	}
	c.Text(30, 92, draw.Strong, "It has an end")
	c.Text(30, 113, draw.Small, "valid_to: 1 April")
	c.Box(left+month, 66, 2*month, 64, draw.Store, "Freeze", "February and March")
	c.Text(30, 192, draw.Strong, "A later one ends it")
	c.Text(30, 213, draw.Small, "cancels: [\"a\"]")
	c.Box(left, 166, 3*month-3, 64, draw.Store, "a: Maria owns it", "until 1 April")
	c.Box(left+3*month+3, 166, 4*month-3, 64, draw.Store, "b: Jonas owns it", "from 1 April")
	c.Text(30, 292, draw.Strong, "It was wrong")
	c.Text(30, 313, draw.Small, "{\"id\": \"c\", \"void\": true}")
	c.Box(left+2*month, 266, 5*month, 64, draw.Quiet, "c: Eva owns it", "taken back, so it never held")
	c.Text(30, 380, draw.Small,
		"The order in which entries arrive does not matter. A cancellation may come before the entry it cancels.")
	return c
}

// entriesWindowsPhone is entriesWindows for a phone.
func entriesWindowsPhone(p *phone) {
	p.Area("It has an end", func() {
		p.Say(draw.Small, "valid_to: 1 April")
		p.Box(draw.Store, "Freeze", "February and March")
	})
	p.Area("A later one ends it", func() {
		p.Say(draw.Small, "cancels: [\"a\"]")
		p.Box(draw.Store, "a: Maria owns it", "until 1 April")
		p.Box(draw.Store, "b: Jonas owns it", "from 1 April")
	})
	p.Area("It was wrong", func() {
		p.Say(draw.Small, "{\"id\": \"c\", \"void\": true}")
		p.Box(draw.Quiet, "c: Eva owns it", "taken back, so it never held")
	})
	p.Say(draw.Small,
		"The order in which entries arrive does not matter. A cancellation may come before the entry it cancels.")
}

// entriesAnswer shows what a model is given for an answer.
func entriesAnswer() *canvas {
	c := draw.New(960, 350, "What the model reads before it answers: facts and the best passages of the right day")
	c.Box(30, 120, 190, 90, draw.People, "A question", "and the day it is about")
	facts := c.Box(270, 40, 200, 90, draw.Store, "Facts", "that hold on that day")
	texts := c.Box(270, 200, 200, 90, draw.Store, "Passages", "of entries that hold on that day")
	rank := c.Box(520, 200, 180, 90, draw.Agent, "Reranker", "keeps the best 10")
	write := c.Box(750, 120, 180, 90, draw.Agent, "Model", "answers and cites, or searches once more")
	c.Arrow("", pt{X: 220, Y: 150}, pt{X: 245, Y: 150}, pt{X: 245, Y: 85}, facts.Left(0))
	c.Arrow("", pt{X: 220, Y: 180}, pt{X: 245, Y: 180}, pt{X: 245, Y: 245}, texts.Left(0))
	c.Across("", texts.Right(0), rank.X)
	c.Arrow("", facts.Right(0), pt{X: 725, Y: 85}, pt{X: 725, Y: 150}, pt{X: write.X, Y: 150})
	c.Arrow("", rank.Right(0), pt{X: 725, Y: 245}, pt{X: 725, Y: 180}, pt{X: write.X, Y: 180})
	c.Text(30, 330, draw.Small,
		"An entry that ended or was taken back is not among them, so it cannot mislead the model.")
	return c
}

// entriesAnswerPhone is entriesAnswer for a phone.
func entriesAnswerPhone(p *phone) {
	p.Box(draw.People, "A question", "and the day it is about")
	p.Down("")
	p.Box(draw.Store, "Facts", "that hold on that day")
	p.Box(draw.Store, "Passages", "of entries that hold on that day")
	p.Down("")
	p.Box(draw.Agent, "Reranker", "keeps the best 10")
	p.Down("")
	p.Box(draw.Agent, "Model", "answers and cites, or searches once more")
	p.Say(draw.Small,
		"An entry that ended or was taken back is not among them, so it cannot mislead the model.")
}

// The drawing of "Use it as a library" in the README: what a host can write itself, bring from outside, or only choose.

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
		{"Search", "another Postgres"},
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

// The diagrams about using what is there: the map of all features, correcting a fact, changing the ontology, history,
// and the files to take away.

// part is one box of a drawing: its colour, its name and what it says.
type part struct {
	tone       draw.Tone
	name, text string
}

// featureFlow is the way of the work through the features, from a source to a checked answer.
var featureFlow = []part{
	{draw.Source, "Bring it in", "Files, calls, spreadsheets, JSON, large loads, Kafka"},
	{draw.Agent, "Argus builds", "Ontology, facts, upkeep, clusters, taxonomies"},
	{draw.Store, "Find answers", "Ask, graph, time travel, live documents, reasoner, SPARQL"},
	{draw.People, "Keep it right", "Review, merging, glossary, alerts, automations, history"},
}

// featureBase is what carries all of that.
var featureBase = []part{
	{draw.Plain, "Agents and people", "MCP for your agents. Teams, roles and sign-in for everybody"},
	{draw.Plain, "Run it your way", "One program. Any model or none. Parts you can replace"},
}

// featuresMap shows all features in the order of the work.
func featuresMap() *canvas {
	c := draw.New(960, 390, "Every feature, in the order of the work")
	for i, s := range featureFlow {
		x := 30 + float64(i)*232
		c.Box(x, 40, 204, 124, s.tone, s.name, s.text)
		if i > 0 {
			c.Across("", pt{X: x - 28, Y: 102}, x)
		}
	}
	c.Arrow("Corrections teach it", pt{X: 828, Y: 164}, pt{X: 828, Y: 220}, pt{X: 364, Y: 220}, pt{X: 364, Y: 164})
	for i, s := range featureBase {
		c.Box(30+float64(i)*464, 270, 436, 84, s.tone, s.name, s.text)
	}
	return c
}

// featuresMapPhone is featuresMap for a phone.
func featuresMapPhone(p *phone) {
	for i, s := range featureFlow {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Say(draw.Small, "Corrections teach it")
	p.Skip()
	for _, s := range featureBase {
		p.Box(s.tone, s.name, s.text)
	}
}

// correctParts are the wrong fact, the person, and the three things that a correction does.
var correctParts = []part{
	{draw.Agent, "Globex, plan: Starter", "read by an agent, and wrong"},
	{draw.People, "You edit it", "The plan is Growth"},
	{draw.Store, "Globex, plan: Growth", "Counts at once, and is locked against the agents"},
	{draw.Quiet, "Globex, plan: Starter", "Kept as rejected, with who said so and why"},
	{draw.Agent, "The agents learn", "The same words are not read the old way again"},
}

// correctFact shows what one correction does.
func correctFact() *canvas {
	c := draw.New(960, 320, "What happens when you correct a fact")
	s := correctParts
	wrong := c.Box(30, 116, 250, 88, s[0].tone, s[0].name, s[0].text)
	you := c.Box(340, 116, 200, 88, s[1].tone, s[1].name, s[1].text)
	c.Across("", wrong.Right(0), you.X)
	for i, b := range s[2:] {
		to := c.Box(620, 24+float64(i)*96, 310, 80, b.tone, b.name, b.text)
		if i == 1 {
			c.Across("", you.Right(0), to.X)
			continue
		}
		c.Arrow("", you.Right(0), pt{X: 580, Y: 160}, pt{X: 580, Y: to.Left(0).Y}, to.Left(0))
	}
	return c
}

// correctFactPhone is correctFact for a phone.
func correctFactPhone(p *phone) {
	for i, s := range correctParts {
		if i == 1 || i == 2 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
}

// changeWays are the three ways to a new version of the ontology.
var changeWays = []part{
	{draw.Agent, "Agents find it", "A new kind of thing that enough texts speak for"},
	{draw.People, "You edit it", "On the map, in plain words or over the API"},
	{draw.People, "The team decides", "A proposal with its effect, a discussion and votes"},
}

// changeEnd is what each of them leads to.
var changeEnd = []part{
	{draw.Store, "A new version", "with who, when and why"},
	{draw.Store, "The data follows", "Entities and facts move. What no longer fits waits for a look"},
}

// ontologyWays shows how the ontology changes.
func ontologyWays() *canvas {
	c := draw.New(960, 330, "Three ways to change the ontology")
	version := c.Box(410, 112, 210, 84, changeEnd[0].tone, changeEnd[0].name, changeEnd[0].text)
	for i, s := range changeWays {
		b := c.Box(30, 24+float64(i)*92, 310, 76, s.tone, s.name, s.text)
		if i == 1 {
			c.Across("", b.Right(0), version.X)
			continue
		}
		c.Arrow("", b.Right(0), pt{X: 375, Y: b.Right(0).Y}, pt{X: 375, Y: 154}, version.Left(0))
	}
	data := c.Box(690, 104, 240, 100, changeEnd[1].tone, changeEnd[1].name, changeEnd[1].text)
	c.Across("", version.Right(0), data.X)
	c.Text(410, 296, draw.Small, "Undo makes one more version, and the data goes back with it.")
	return c
}

// ontologyWaysPhone is ontologyWays for a phone.
func ontologyWaysPhone(p *phone) {
	for _, s := range changeWays {
		p.Box(s.tone, s.name, s.text)
	}
	for _, s := range changeEnd {
		p.Down("")
		p.Box(s.tone, s.name, s.text)
	}
	p.Say(draw.Small, "Undo makes one more version, and the data goes back with it.")
}

// listParts are a name in a text, what is asked about it, and what becomes of it when it is on the list and when not.
var listParts = []part{
	{draw.Agent, "A name in a text", "Agents read “Launch Complex 39B”"},
	{draw.Plain, "On the fixed list?", "By its name or one of its other names"},
	{draw.Store, "Linked", "Its facts count at once"},
	{draw.Plain, "Waits in Review", "with its facts, beside the closest names"},
}

// listAnswers are what a person can say about a name that waits.
var listAnswers = []part{
	{draw.People, "Another name", "The two are one"},
	{draw.People, "Accept", "It joins the list"},
	{draw.People, "Reject", "It is set aside"},
}

// fixedList shows what happens to a name when its class is a fixed list.
func fixedList() *canvas {
	c := draw.New(960, 350, "A class whose list is fixed")
	box := func(x, y, w float64, p part) draw.Rect { return c.Box(x, y, w, 80, p.tone, p.name, p.text) }
	name, ask := box(30, 130, 230, listParts[0]), box(310, 130, 220, listParts[1])
	linked, waits := box(610, 30, 320, listParts[2]), box(610, 130, 320, listParts[3])
	c.Across("", name.Right(0), ask.X)
	c.Arrow("yes", ask.Top(0), pt{X: ask.Top(0).X, Y: linked.Left(0).Y}, linked.Left(0))
	c.Across("no", ask.Right(0), waits.X)
	for i, p := range listAnswers {
		b := box(310+float64(i)*210, 250, 200, p)
		c.Arrow("", pt{X: 770, Y: 210}, pt{X: 770, Y: 230}, pt{X: b.Top(0).X, Y: 230}, b.Top(0))
	}
	return c
}

// fixedListPhone is fixedList for a phone.
func fixedListPhone(p *phone) {
	for i, s := range listParts {
		if i > 0 {
			p.Down([]string{"", "", "yes", "no"}[i])
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Down("")
	for _, s := range listAnswers {
		p.Box(s.tone, s.name, s.text)
	}
}

// logViews are the views of the History screen.
var logViews = []part{
	{draw.Plain, "Ontology versions", "What did each version change?"},
	{draw.Plain, "Compare two versions", "What is different between them?"},
	{draw.Plain, "All changes", "What did agents and people do?"},
	{draw.Plain, "What people did", "Who did what?"},
}

// logParts are who writes the record, and the record.
var logParts = []part{
	{draw.Agent, "Agents", "read, join and end facts"},
	{draw.People, "People", "correct, merge and decide"},
	{draw.Store, "One record of changes", "Who, when, why, and what it was before. Lines are added, never erased"},
}

// historyViews shows that all views of history read one record.
func historyViews() *canvas {
	c := draw.New(960, 360, "One record of every change, seen four ways")
	agents := c.Box(30, 60, 220, 76, logParts[0].tone, logParts[0].name, logParts[0].text)
	people := c.Box(30, 176, 220, 76, logParts[1].tone, logParts[1].name, logParts[1].text)
	log := c.Box(320, 60, 250, 192, logParts[2].tone, logParts[2].name, logParts[2].text)
	c.Across("", agents.Right(0), log.X)
	c.Across("", people.Right(0), log.X)
	c.Arrow("", log.Right(0), pt{X: 610, Y: 156}, pt{X: 650, Y: 156})
	area := c.Area(650, 20, 280, 324, "History")
	for i, s := range logViews {
		c.Box(area.X+16, 54+float64(i)*70, 248, 62, s.tone, s.name, s.text)
	}
	c.Text(30, 310, draw.Small, "Undo adds a line of its own, so it can be undone too.")
	return c
}

// historyViewsPhone is historyViews for a phone.
func historyViewsPhone(p *phone) {
	p.Box(logParts[0].tone, logParts[0].name, logParts[0].text)
	p.Box(logParts[1].tone, logParts[1].name, logParts[1].text)
	p.Down("")
	p.Box(logParts[2].tone, logParts[2].name, logParts[2].text)
	p.Down("")
	p.Area("History", func() {
		for _, s := range logViews {
			p.Box(s.tone, s.name, s.text)
		}
	})
	p.Say(draw.Small, "Undo adds a line of its own, so it can be undone too.")
}

// takeAways pair a need with the files that serve it.
var takeAways = [][2]part{
	{
		{draw.People, "Open a list in a spreadsheet", ""},
		{draw.Plain, "CSV, JSON Lines", "entities, facts, the glossary"},
	},
	{{draw.People, "Fill a graph database", ""}, {draw.Plain, "Turtle, JSON-LD", "entities and facts"}},
	{{draw.People, "Check data from elsewhere", ""}, {draw.Plain, "SHACL, JSON Schema", "the rules of the ontology"}},
	{{draw.People, "Share the ontology", ""}, {draw.Plain, "OWL, LinkML", "with its review status"}},
	{{draw.People, "Keep everything", ""}, {draw.Plain, "Turtle with history", "every version, with its dates"}},
}

// takeAway shows which file fits which need.
func takeAway() *canvas {
	c := draw.New(960, 430, "Which file to take for what")
	argus := c.Box(30, 40, 170, 354, draw.Store, "Your graph in Argus",
		"Ontology, entities, facts, and their whole past")
	for i, s := range takeAways {
		y := 40 + float64(i)*74
		file := c.Box(270, y, 290, 58, s[1].tone, s[1].name, s[1].text)
		need := c.Box(630, y, 300, 58, s[0].tone, s[0].name)
		c.Across("", pt{X: argus.X + argus.W, Y: y + 29}, file.X)
		c.Across("", file.Right(0), need.X)
	}
	return c
}

// takeAwayPhone is takeAway for a phone.
func takeAwayPhone(p *phone) {
	p.Box(draw.Store, "Your graph in Argus",
		"Ontology, entities, facts, and their whole past")
	p.Down("")
	for _, s := range takeAways {
		p.Card(draw.Plain, s[0].name, [2]string{s[1].name, s[1].text})
	}
}

// The drawing of docs/pages/guidance.html: whose words a model gets, from the widest to the narrowest, and what stays.

// guides are the layers that can say something about a part of the work.
var guides = []struct {
	tone       draw.Tone
	name, says string
}{
	{draw.Store, "Standard text", "ships with Argus, one per part"},
	{draw.People, "For all namespaces", "argus.yaml: “We sell booking software.”"},
	{draw.People, "Your namespace", "“Always note prices.”"},
	{draw.People, "One question", "“Answer in Greek.”"},
}

// guidanceLayers shows the four layers going into one call.
func guidanceLayers() *canvas {
	c := draw.New(960, 400, "Whose words a model gets")
	ask := c.Box(480, 128, 200, 90, draw.Agent, "A step asks a model", "all of them together, in this order")
	for i, g := range guides {
		b := c.Box(30, 30+float64(i)*86, 330, 66, g.tone, g.name, g.says)
		c.Rule(b.Right(0), pt{X: 410, Y: b.Right(0).Y})
	}
	c.Rule(pt{X: 410, Y: 63}, pt{X: 410, Y: 321})
	c.Across("", pt{X: 410, Y: 173}, ask.X)
	out := c.Box(740, 128, 190, 90, draw.Store, "Facts or an answer", "each with its quote")
	c.Across("", ask.Right(0), out.X)
	c.Box(480, 278, 450, 76, draw.Plain, "What nobody can change here", "quotes, sources and the form of the answer")
	return c
}

// guidanceLayersPhone is guidanceLayers for a phone.
func guidanceLayersPhone(p *phone) {
	for _, g := range guides {
		p.Box(g.tone, g.name, g.says)
	}
	p.Down("")
	p.Box(draw.Agent, "A step asks a model", "all of them together, in this order")
	p.Down("")
	p.Box(draw.Store, "Facts or an answer", "each with its quote")
	p.Box(draw.Plain, "What nobody can change here", "quotes, sources and the form of the answer")
}

// The diagrams of what is stored and what is counted: the records behind a fact, how the budget cap holds, and how a
// replacement for a part is checked.

// records follows one fact down to the words it came from and up to the ontology it fits.
func records() *canvas {
	c := draw.New(960, 470, "What is stored for one fact")
	c.Area(30, 30, 900, 110, "")
	c.Text(46, 90, draw.Strong, "Ontology")
	class := c.Box(230, 50, 200, 70, draw.Store, "Class", "Account")
	prop := c.Box(480, 50, 200, 70, draw.Store, "Property", "uses")
	kind := c.Box(710, 50, 200, 70, draw.Store, "Class", "Tool")
	c.Area(30, 176, 900, 130, "")
	c.Text(46, 246, draw.Strong, "Knowledge")
	who := c.Box(230, 206, 170, 70, draw.Store, "Entity", "Globex")
	fact := c.Box(450, 196, 260, 90, draw.Store, "Fact", "true since May, known since 10 June, unreviewed")
	what := c.Box(760, 206, 150, 70, draw.Store, "Entity", "Teams")
	c.Area(30, 342, 900, 110, "")
	c.Text(46, 402, draw.Strong, "Documents")
	doc := c.Box(230, 362, 170, 70, draw.Source, "Document", "the call")
	part := c.Box(450, 362, 200, 70, draw.Source, "Passage", "what Dana said")
	quote := c.Box(700, 362, 210, 70, draw.Source, "Quote", "the exact words")
	c.Down("", who.Top(0), class.Y+class.H)
	c.Down("", fact.Top(0), prop.Y+prop.H)
	c.Down("", what.Top(0), kind.Y+kind.H)
	c.Across("", fact.Left(0), who.X+who.W)
	c.Across("", fact.Right(0), what.X)
	c.Arrow("", pt{X: 680, Y: 286}, pt{X: 680, Y: 324}, pt{X: 805, Y: 324}, quote.Top(0))
	c.Across("", quote.Left(0), part.X+part.W)
	c.Across("", part.Left(0), doc.X+doc.W)
	return c
}

// recordsPhone is records for a phone.
func recordsPhone(p *phone) {
	p.Area("Ontology", func() {
		p.Card(draw.Store, "", [2]string{"Class", "Account"}, [2]string{"Property", "uses"},
			[2]string{"Class", "Tool"})
	})
	p.Down("says what can exist")
	p.Area("Knowledge", func() {
		p.Pair(draw.Store, []string{"Entity", "Globex"}, []string{"Entity", "Teams"})
		p.Box(draw.Store, "Fact", "Globex uses Teams", "true since May, known since 10 June, unreviewed")
	})
	p.Down("points at")
	p.Area("Documents", func() {
		p.Box(draw.Source, "Quote", "the exact words")
		p.Down("in")
		p.Box(draw.Source, "Passage", "what Dana said")
		p.Down("of")
		p.Box(draw.Source, "Document", "the call")
	})
}

// budget shows the three things that can happen to a call when there is a cap.
func budget() *canvas {
	c := draw.New(960, 372, "A cap of 10 dollars, and three calls that want to start")
	const left, dollar = 200, 73.0
	c.Shape(left, 60, 10*dollar, 46, draw.Plain, "cap")
	c.Bar(left, 60, 6*dollar, 46, draw.Store)
	c.Bar(left+6*dollar+2, 60, 2*dollar-2, 46, draw.Agent)
	c.Text(30, 88, draw.Strong, "The cap")
	c.Text(left, 48, draw.Small, "$6 spent")
	c.Text(left+6*dollar, 48, draw.Small, "$2 set aside")
	c.Text(left+8*dollar+10, 48, draw.Small, "$2 free")
	for i, r := range budgetCalls {
		y := 140 + float64(i)*72
		c.Text(30, y+34, draw.Strong, r.name)
		c.Box(left, y, 10*dollar, 58, r.tone, r.what, r.why)
	}
	return c
}

// budgetCalls are three calls by the most they can cost, and what happens to each.
var budgetCalls = []struct {
	name, what, why string
	tone            draw.Tone
}{
	{"At most $1", "It is made", "$1 is set aside, until the real cost takes its place.", draw.Store},
	{"At most $3", "It waits", "It fits once the call under way turns out cheaper than planned.", draw.Agent},
	{"At most $5", "It is refused", "It would not fit even alone. The error says what was spent.", draw.Quiet},
}

// budgetPhone is budget for a phone.
func budgetPhone(p *phone) {
	r := p.Reserve(96)
	dollar := r.W / 10
	p.Text(r.X, r.Y+16, draw.Strong, "The cap")
	p.Shape(r.X, r.Y+28, r.W, 36, draw.Plain, "cap")
	p.Bar(r.X, r.Y+28, 6*dollar, 36, draw.Store)
	p.Bar(r.X+6*dollar+2, r.Y+28, 2*dollar-2, 36, draw.Agent)
	p.Text(r.X, r.Y+84, draw.Small, "$6 spent")
	p.Text(r.X+4.6*dollar, r.Y+84, draw.Small, "$2 set aside")
	p.Text(r.X+8.2*dollar, r.Y+84, draw.Small, "$2 free")
	for _, call := range budgetCalls {
		p.Box(call.tone, call.name+": "+call.what, call.why)
	}
}

// sameTests shows that one test suite decides whether a part fits.
func sameTests() *canvas {
	c := draw.New(960, 300, "One set of tests for every version of a part")
	face := c.Box(30, 111, 200, 78, draw.Plain, "The interface", "for example search.Index")
	for i, v := range versions {
		y := 30 + float64(i)*84
		b := c.Box(310, y, 250, 72, v.tone, v.name, v.text)
		c.Arrow("", face.Right(0), pt{X: 270, Y: 150}, pt{X: 270, Y: y + 36}, b.Left(0))
		c.Across("", b.Right(0), 640)
	}
	c.Box(640, 30, 290, 240, draw.Agent, "The same tests", "They ask only for what the interface promises.",
		"When they pass, the rest of Argus works on it.")
	return c
}

// versions are three implementations of one interface.
var versions = []struct {
	name, text string
	tone       draw.Tone
}{
	{"In memory", "comes with core", draw.Store},
	{"On a server", "comes with argus-platform", draw.Store},
	{"Yours", "whatever you run already", draw.Quiet},
}

// sameTestsPhone is sameTests for a phone.
func sameTestsPhone(p *phone) {
	p.Box(draw.Plain, "The interface", "for example search.Index")
	p.Branch(func() {
		for _, v := range versions {
			p.Box(v.tone, v.name, v.text)
		}
	})
	p.Down("each has to pass")
	p.Box(draw.Agent, "The same tests", "They ask only for what the interface promises.",
		"When they pass, the rest of Argus works on it.")
}

// rateLimits follows a call past the limits that count it, to its provider.
func rateLimits() *canvas {
	c := draw.New(960, 330, "The limits a call passes on its way to a model")
	call := c.Box(30, 60, 130, 90, draw.Agent, "A call", "from any process")
	from, end := call.Right(0), call.X+call.W
	for i, g := range limitGates {
		b := c.Box(200+float64(i)*180, 60, 150, 90, draw.Store, g.name, g.text)
		c.Across("", from, b.X)
		from, end = b.Right(0), b.X+b.W
	}
	p := c.Box(end+50, 60, 170, 90, draw.Source, "The provider", "answers")
	c.Across("", from, p.X)
	pause := c.Box(560, 220, 370, 80, draw.Quiet, "The model pauses for this key",
		"as long as the provider asks, else 5 seconds and longer each time")
	c.Dashed("", p.Bottom(0), pt{X: p.X + p.W/2, Y: pause.Y})
	c.Text(p.X-92, 190, draw.Small, "or refuses: too many calls")
	c.Note(200, 214, 320, draw.Body, limitsNote)
	return c
}

// limitGates are the limits in the order a call passes them.
var limitGates = []struct{ name, text string }{
	{"Namespace", "waits for its turn here"},
	{"Workspace", "then here"},
	{"The key", "and last here"},
}

// limitsNote says why the order matters.
const limitsNote = "A workspace that waits for its own limit does not hold up the others."

// rateLimitsPhone is rateLimits for a phone.
func rateLimitsPhone(p *phone) {
	p.Box(draw.Agent, "A call", "from any process")
	for _, g := range limitGates {
		p.Down("")
		p.Box(draw.Store, g.name, g.text)
	}
	p.Down("")
	p.Box(draw.Source, "The provider", "answers")
	p.Maybe("or refuses: too many calls")
	p.Box(draw.Quiet, "The model pauses for this key",
		"as long as the provider asks, else 5 seconds and longer each time")
	p.Say(draw.Body, limitsNote)
}

// The drawings of docs/pages/architecture.html: the two layers, and what a new document sets off.

// layers stacks the knowledge base on a document store, with the one door between them.
func layers() *canvas {
	c := draw.New(960, 540, "Two layers with one door between them")
	c.Area(30, 30, 900, 160, "Knowledge base")
	for i, p := range [][2]string{
		{"Ontology", "kinds and links"},
		{"Facts", "with their quotes"},
		{"Entities", "who and what"},
		{"Answers", "ask, review, alerts"},
	} {
		c.Box(50+float64(i)*218, 74, 206, 64, draw.Agent, p[0], p[1])
	}
	c.Text(50, 170, draw.Small, "Uses rules or a model. Never reads a file or a table of documents itself.")
	door := c.Box(330, 234, 300, 60, draw.Plain, "ports/documents", "get, list, search, what changed")
	c.Down("asks", pt{X: 480, Y: 190}, door.Y)
	c.Area(30, 338, 900, 172, "Document store, one of these")
	c.Down("", door.Bottom(0), 338)
	c.Box(50, 384, 424, 82, draw.Store, "The one Argus comes with", "files in, text and passages kept, search by words",
		"and by meaning, every version readable")
	c.Box(486, 384, 206, 82, draw.Store, "In memory", "for tests and quick tries")
	c.Box(704, 384, 206, 82, draw.Quiet, "Yours", "a wiki, a search server, a records system")
	c.Text(50, 492, draw.Small, "Needs no model, and knows nothing of facts.")
	return c
}

// newDocument follows one new document up into the knowledge base.
func newDocument() *canvas {
	c := draw.New(960, 310, "How the knowledge base hears of a new document")
	file := c.Box(30, 40, 160, 80, draw.Source, "A new document", "in the document store")
	list := c.Box(240, 40, 190, 80, draw.Store, "The list of changes", "new, changed or deleted")
	job := c.Box(480, 40, 190, 80, draw.Agent, "A job reads it", "in the background")
	facts := c.Box(740, 40, 190, 80, draw.Store, "Facts", "each with a quote from it")
	c.Across("", file.Right(0), list.X)
	c.Across("", list.Right(0), job.X)
	c.Across("", job.Right(0), facts.X)
	gone := c.Box(480, 200, 190, 80, draw.Quiet, "It was deleted", "what was read from it goes too")
	c.Arrow("", list.Bottom(0), pt{X: 335, Y: 240}, gone.Left(0))
	c.Arrow("", gone.Right(0), pt{X: 835, Y: 240}, facts.Bottom(0))
	return c
}

// layersPhone is layers for a phone.
func layersPhone(p *phone) {
	p.Area("Knowledge base", func() {
		p.Pair(draw.Agent, []string{"Ontology", "kinds and links"}, []string{"Facts", "with their quotes"})
		p.Pair(draw.Agent, []string{"Entities", "who and what"}, []string{"Answers", "ask, review, alerts"})
		p.Say(draw.Small, "Uses rules or a model. Never reads a file or a table of documents itself.")
	})
	p.Down("asks")
	p.Box(draw.Plain, "ports/documents", "get, list, search, what changed")
	p.Down("")
	p.Area("Document store, one of these", func() {
		p.Box(draw.Store, "The one Argus comes with",
			"files in, text and passages kept, search by words and by meaning, every version readable")
		p.Box(draw.Store, "In memory", "for tests and quick tries")
		p.Box(draw.Quiet, "Yours", "a wiki, a search server, a records system")
		p.Say(draw.Small, "Needs no model, and knows nothing of facts.")
	})
}

// newDocumentPhone is newDocument for a phone.
func newDocumentPhone(p *phone) {
	p.Box(draw.Source, "A new document", "in the document store")
	p.Down("")
	p.Box(draw.Store, "The list of changes", "new, changed or deleted")
	p.Branch(func() {
		p.Box(draw.Agent, "A job reads it", "in the background")
		p.Down("")
		p.Box(draw.Store, "Facts", "each with a quote from it")
		p.Box(draw.Quiet, "It was deleted", "what was read from it goes too")
	})
}

// The drawings of docs/pages/live-documents.html: what a document is made of, how it stays current, and its versions.

const (
	livedocName  = "“About Globex”"
	livedocAsks  = "“What to know about Globex before a call.”"
	livedocAlone = "Every section is written on its own, so a change to one leaves the others alone."
	livedocNoLLM = "The check asks no model, so a change that touches nothing costs nothing."
)

// livedocSections are the sections of the example: the title, a sentence of it, and what that rests on.
var livedocSections = [][3]string{
	{"In short", "Globex is on Scale with 379 seats. [1] [2]", "2 facts"},
	{"People", "Ana Silva runs the account. [3]", "1 fact and its quote"},
	{"Open points", "They asked for single sign-on in May. [4]", "1 passage of a call"},
}

// livedocParts puts the description, the written sections and their sources side by side.
func livedocParts() *canvas {
	c := draw.New(960, 390, "You describe a document, and Argus writes it with its sources")
	c.Text(30, 48, draw.Heading, "You say")
	c.Text(290, 48, draw.Heading, "Argus writes")
	c.Text(740, 48, draw.Heading, "It rests on")
	you := c.Box(30, 64, 210, 100, draw.People, livedocName, livedocAsks)
	for i, s := range livedocSections {
		y := 64 + float64(i)*88
		b := c.Box(290, y, 390, 72, draw.Agent, s[0], s[1])
		from := c.Box(740, y, 190, 72, draw.Store, s[2])
		c.Rule(b.Right(0), from.Left(0))
	}
	c.Across("", you.Right(-14), 290)
	c.Box(30, 332, 900, 40, draw.Plain, livedocAlone)
	return c
}

// livedocPartsPhone is livedocParts for a phone.
func livedocPartsPhone(p *phone) {
	p.Say(draw.Heading, "You say")
	p.Box(draw.People, livedocName, livedocAsks)
	p.Down("")
	p.Area("Argus writes", func() {
		for _, s := range livedocSections {
			p.Box(draw.Agent, s[0], s[1], "It rests on "+s[2])
		}
	})
	p.Box(draw.Plain, livedocAlone)
}

// livedocRefresh follows a change of the knowledge to the sections it touches.
func livedocRefresh() *canvas {
	c := draw.New(960, 444, "How a change reaches the text")
	change := c.Box(30, 60, 170, 100, draw.People, "Something changes", "a fact, a source or a review")
	wait := c.Box(250, 60, 170, 100, draw.Agent, "Wait half a minute", "many changes, one check")
	check := c.Box(470, 60, 200, 100, draw.Agent, "Compare", "the sources of each section, then and now")
	same := c.Box(740, 60, 190, 100, draw.Quiet, "All the same", "nothing happens")
	c.Across("", change.Right(0), wait.X)
	c.Across("", wait.Right(0), check.X)
	c.Dashed("", check.Right(0), same.Left(0))
	stale := c.Box(470, 216, 200, 100, draw.Plain, "Out of date", "the page says what changed")
	c.Down("differs", check.Bottom(0), stale.Y)
	own := c.Box(740, 216, 190, 100, draw.People, "Your own words", "stay, with the mark")
	c.Across("", stale.Right(0), own.X)
	write := c.Box(250, 216, 170, 100, draw.Agent, "Write again", "only these sections, within the budget")
	c.Arrow("", stale.Left(0), write.Right(0))
	c.Arrow("", write.Left(0), pt{X: 200, Y: write.Left(0).Y})
	c.Box(30, 216, 170, 100, draw.Store, "Current again", "the old text stays as a version")
	c.Box(30, 356, 900, 58, draw.Plain, livedocNoLLM)
	return c
}

// livedocRefreshPhone is livedocRefresh for a phone.
func livedocRefreshPhone(p *phone) {
	p.Box(draw.People, "Something changes", "a fact, a source or a review")
	p.Down("")
	p.Box(draw.Agent, "Wait half a minute", "many changes, one check")
	p.Down("")
	p.Box(draw.Agent, "Compare", "the sources of each section, then and now")
	p.Branch(func() {
		p.Box(draw.Quiet, "All the same", "nothing happens")
		p.Area("differs", func() {
			p.Box(draw.Plain, "Out of date", "the page says what changed")
			p.Down("")
			p.Box(draw.Agent, "Write again", "only these sections, within the budget")
			p.Down("")
			p.Box(draw.Store, "Current again", "the old text stays as a version")
			p.Skip()
			p.Box(draw.People, "Your own words", "stay, with the mark")
		})
	})
	p.Box(draw.Plain, livedocNoLLM)
}

// livedocTexts are the versions of the example: the day, why it was written, and what it says.
var livedocTexts = [][3]string{
	{"3 March", "first written", "Globex is on Launch."},
	{"9 June", "a fact changed", "Globex is on Scale."},
	{"2 October", "a call was added", "Globex is on Scale and wants to leave."},
}

// livedocVersions sets the versions of a document on a line of time, with the two ways to look back.
func livedocVersions() *canvas {
	c := draw.New(960, 400, "Two ways to look back")
	const line = 170.0
	for i, v := range livedocTexts {
		x := 30 + float64(i)*310
		c.Box(x, 30, 280, 84, draw.Store, v[2], v[1])
		c.Rule(pt{X: x + 140, Y: 114}, pt{X: x + 140, Y: line})
		c.Dot(pt{X: x + 140, Y: line}, draw.Store)
		c.Center(x+140, line+26, draw.Strong, v[0])
	}
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	c.Box(30, 240, 435, 130, draw.Plain, "What did it say on 1 July?",
		"The text of 9 June, word for word as it was kept.")
	c.Box(495, 240, 435, 130, draw.Agent, "How would it read about 1 April?",
		"Written now from the facts that held on that day. It is shown and not kept.")
	return c
}

// livedocVersionsPhone is livedocVersions for a phone. Time runs downwards.
func livedocVersionsPhone(p *phone) {
	for i, v := range livedocTexts {
		if i > 0 {
			p.Down("")
		}
		p.Card(draw.Store, v[2], [2]string{v[0], v[1]})
	}
	p.Skip()
	p.Box(draw.Plain, "What did it say on 1 July?", "The text of 9 June, word for word as it was kept.")
	p.Box(draw.Agent, "How would it read about 1 April?",
		"Written now from the facts that held on that day. It is shown and not kept.")
}

// The drawing of merging two classes in docs/pages/review.html: both before, what a person sees first, the one that is
// left, and the way back.

// The words of the drawing, the same in both shapes.
const (
	mergeSees  = "What moves, what both have, and what does not fit."
	mergeAlso  = "also called “subscriber”"
	mergeApart = "Nobody is asked about the two again."
)

// merging follows two classes that mean the same into one, and back.
func merging() *canvas {
	c := draw.New(960, 376, "Two classes that mean the same become one")
	sub := c.Box(30, 40, 220, 84, draw.Store, "subscriber", "3 entities, seats")
	acc := c.Box(30, 154, 220, 84, draw.Store, "account", "14 entities, seat count")
	c.Box(340, 84, 240, 110, draw.People, "You see both side by side", mergeSees)
	c.Arrow("", sub.Right(0), pt{X: 295, Y: 82}, pt{X: 295, Y: 124}, pt{X: 340, Y: 124})
	c.Arrow("", acc.Right(0), pt{X: 295, Y: 196}, pt{X: 295, Y: 154}, pt{X: 340, Y: 154})
	one := c.Box(690, 40, 240, 84, draw.Store, "account", "17 entities, seat count", mergeAlso)
	c.Box(690, 154, 240, 84, draw.Plain, "Kept apart", mergeApart)
	c.Across("Merge", pt{X: 580, Y: 104}, one.X)
	c.Across("Different", pt{X: 580, Y: 176}, one.X)
	c.Box(30, 290, 900, 58, draw.Plain, "Undo puts it all back",
		"The class, its name and its entities. What you moved elsewhere since stays where you put it.")
	return c
}

// mergingPhone is merging for a phone.
func mergingPhone(p *phone) {
	p.Box(draw.Store, "subscriber", "3 entities, seats")
	p.Box(draw.Store, "account", "14 entities, seat count")
	p.Down("")
	p.Box(draw.People, "You see both side by side", mergeSees)
	p.Down("Merge")
	p.Box(draw.Store, "account", "17 entities, seat count", mergeAlso)
	p.Skip()
	p.Area("Different", func() { p.Box(draw.Plain, "Kept apart", mergeApart) })
	p.Skip()
	p.Box(draw.Plain, "Undo puts it all back",
		"The class, its name and its entities. What you moved elsewhere since stays where you put it.")
}

// The drawings of splitting, the reverse of merging.
const (
	splitHints = "Argus suggests a part for each, from its name, its properties and the quotes."
	splitUndo  = "The class, its properties and its entities. What you moved elsewhere since stays where you put it."
)

// splitting follows a class that covers two things into its parts.
func splitting() *canvas {
	c := draw.New(960, 446, "One class that covers two things becomes two")
	whole := c.Box(30, 126, 200, 96, draw.Store, "contact", "18 entities, email, job title")
	you := c.Box(300, 114, 240, 120, draw.People, "You name the parts", splitHints)
	c.Across("Split", whole.Right(0), you.X)
	buyer := c.Box(690, 30, 240, 78, draw.Store, "buyer", "6 entities, job title")
	c.Box(690, 135, 240, 78, draw.Store, "user", "9 entities, email")
	wait := c.Box(690, 240, 240, 78, draw.Plain, "Review", "3 entities that could be either")
	c.Arrow("", you.Right(0), pt{X: 615, Y: 174}, pt{X: 615, Y: 69}, buyer.Left(0))
	c.Across("", you.Right(0), 690)
	c.Arrow("", you.Right(0), pt{X: 615, Y: 174}, pt{X: 615, Y: 279}, wait.Left(0))
	c.Box(30, 360, 900, 58, draw.Plain, "Undo puts it all back", splitUndo)
	return c
}

// splittingPhone is splitting for a phone.
func splittingPhone(p *phone) {
	p.Box(draw.Store, "contact", "18 entities, email, job title")
	p.Down("Split")
	p.Box(draw.People, "You name the parts", splitHints)
	p.Down("")
	p.Box(draw.Store, "buyer", "6 entities, job title")
	p.Box(draw.Store, "user", "9 entities, email")
	p.Box(draw.Plain, "Review", "3 entities that could be either")
	p.Skip()
	p.Box(draw.Plain, "Undo puts it all back", splitUndo)
}

// The words of the drawing of whole ontologies in docs/pages/ontology.html.
const (
	wholeOther = "Its classes, entities, facts, quotes and documents"
	wholeFile  = "Classes and properties, in OWL or JSON"
	wholeMatch = "Each class is the same as one here, new, or left out."
	wholePart  = "The classes you choose, all below them and all that is known"
	wholeBack  = "Merge it back at any time"
)

// wholeOntologies shows what comes into a namespace and what can leave it.
func wholeOntologies() *canvas {
	c := draw.New(960, 330, "Another ontology comes in, and a part can move out")
	other := c.Box(30, 30, 210, 100, draw.Store, "Another namespace", wholeOther)
	file := c.Box(30, 166, 210, 84, draw.Plain, "A file", wholeFile)
	match := c.Box(300, 84, 190, 112, draw.People, "Matched", wholeMatch)
	c.Arrow("", other.Right(0), pt{X: 270, Y: 80}, pt{X: 270, Y: 125}, pt{X: 300, Y: 125})
	c.Arrow("", file.Right(0), pt{X: 270, Y: 208}, pt{X: 270, Y: 155}, pt{X: 300, Y: 155})
	yours := c.Box(570, 84, 140, 112, draw.Store, "Yours", "One namespace, one ontology")
	c.Across("Merge", match.Right(0), yours.X)
	part := c.Box(780, 72, 150, 136, draw.Store, "A new one", wholePart)
	c.Across("Split", yours.Right(0), part.X)
	c.Arrow(wholeBack, part.Bottom(0), pt{X: 855, Y: 290}, pt{X: 640, Y: 290}, yours.Bottom(0))
	return c
}

// wholeOntologiesPhone is wholeOntologies for a phone.
func wholeOntologiesPhone(p *phone) {
	p.Box(draw.Store, "Another namespace", wholeOther)
	p.Box(draw.Plain, "A file", wholeFile)
	p.Down("")
	p.Box(draw.People, "Matched", wholeMatch)
	p.Down("Merge")
	p.Box(draw.Store, "Yours", "One namespace, one ontology")
	p.Down("Split")
	p.Box(draw.Store, "A new one", wholePart+". "+wholeBack+".")
}

// The diagrams of docs/pages/review.html: corrections, the order of the queue, what agents suggest, and alerts.

// verdicts are what a person can say about a fact, and what follows.
var verdicts = []struct {
	say, name, means string
	tone             draw.Tone
}{
	{"“That is right.”", "Accepted", "Live and locked. Agents leave it alone.", draw.Store},
	{"“Almost, it is Scale.”", "Reviewed", "Live and locked, with the person's value.", draw.Store},
	{"“That is wrong.”", "Rejected", "Gone from view, kept for the record. Agents may not add it again.",
		draw.Quiet},
}

// review shows the four review statuses and what each means for the agents.
func review() *canvas {
	c := draw.New(960, 350, "A fact is live from the start, and a person's verdict decides what agents may still do")
	live := c.Box(30, 136, 230, 78, draw.Agent, "Unreviewed", "live, written by an agent, may still change")
	for i, v := range verdicts {
		y := 30 + float64(i)*106
		say := c.Box(330, y, 230, 78, draw.People, v.say)
		c.Box(630, y, 300, 78, v.tone, v.name, v.means)
		c.Arrow("", live.Right(0), pt{X: 295, Y: 175}, pt{X: 295, Y: y + 39}, say.Left(0))
		c.Across("", say.Right(0), 630)
	}
	return c
}

// learning is the loop that orders the review queue.
func learning() *canvas {
	c := draw.New(960, 280, "Each verdict teaches Argus which facts to show next")
	a := c.Box(30, 30, 260, 86, draw.Agent, "Score every open fact",
		"How likely is it wrong, and how much depends on it?")
	b := c.Box(350, 30, 260, 86, draw.Plain, "Show the most useful one", "Now and then a random one, as a spot check.")
	p := c.Box(670, 30, 260, 86, draw.People, "A person decides", "Accept, edit or reject. It takes a few seconds.")
	c.Across("", a.Right(0), b.X)
	c.Across("", b.Right(0), p.X)
	l := c.Box(350, 176, 260, 74, draw.Store, "Learn from the verdict", "Facts like this one get a new score.")
	c.Arrow("", p.Bottom(0), pt{X: 800, Y: 213}, l.Right(0))
	c.Arrow("", l.Left(0), pt{X: 160, Y: 213}, a.Bottom(0))
	return c
}

// suggestions follows a suggestion of an agent to a person's yes or no.
func suggestions() *canvas {
	c := draw.New(960, 300, "An agent suggests a fact, and a person accepts or rejects it")
	agent := c.Box(30, 101, 200, 96, draw.Agent, "An agent", "suggests a fact, or reports a wrong answer")
	wait := c.Box(290, 101, 200, 96, draw.Plain, "Waiting", "The graph does not change. Nobody sees it as a fact.")
	you := c.Box(550, 101, 130, 96, draw.People, "You decide")
	yes := c.Box(740, 25, 190, 96, draw.Store, "Accepted", "In the graph, locked, with the agent's name on it.")
	no := c.Box(740, 177, 190, 96, draw.Quiet, "Rejected", "No fact changes. It does not come back.")
	c.Across("", agent.Right(0), wait.X)
	c.Across("", wait.Right(0), you.X)
	c.Arrow("", you.Right(0), pt{X: 710, Y: 149}, pt{X: 710, Y: 73}, yes.Left(0))
	c.Arrow("", you.Right(0), pt{X: 710, Y: 149}, pt{X: 710, Y: 225}, no.Left(0))
	return c
}

// alerts shows how one change finds the people who care.
func alerts() *canvas {
	c := draw.New(960, 330, "How a change in the graph reaches the people who care about it")
	src := c.Box(30, 126, 240, 78, draw.Store, "Something changed", "A new version of a fact is in the version log.")
	kinds := c.Area(330, 30, 260, 270, "What kind of change?")
	for i, t := range [][2]string{
		{"Contradiction", "a newer source disagrees"},
		{"Ending", "its end date is near"},
		{"Change", "a new value or a new name"},
	} {
		c.Box(346, 70+float64(i)*74, 228, 62, draw.Agent, t[0], t[1])
	}
	c.Across("", src.Right(0), kinds.X)
	for i, t := range [][2]string{
		{"Whoever watches it", "the entity, its class or a property"},
		{"Whoever confirmed it", "their word may be out of date"},
		{"Whoever owns it", "or has it assigned"},
	} {
		y := 30 + float64(i)*96
		c.Box(660, y, 270, 78, draw.People, t[0], t[1])
		c.Across("", pt{X: 590, Y: y + 39}, 660)
	}
	return c
}

// reviewPhone is review for a phone.
func reviewPhone(p *phone) {
	p.Box(draw.Agent, "Unreviewed", "live, written by an agent, may still change")
	p.Branch(func() {
		for _, v := range verdicts {
			p.Box(draw.People, v.say)
			p.Down("")
			p.Box(v.tone, v.name, v.means)
		}
	})
}

// learningPhone is learning for a phone.
func learningPhone(p *phone) {
	p.Narrow()
	first := p.Box(draw.Agent, "Score every open fact", "How likely is it wrong, and how much depends on it?")
	p.Down("")
	p.Box(draw.Plain, "Show the most useful one", "Now and then a random one, as a spot check.")
	p.Down("")
	p.Box(draw.People, "A person decides", "Accept, edit or reject. It takes a few seconds.")
	p.Down("")
	p.Box(draw.Store, "Learn from the verdict", "Facts like this one get a new score.")
	p.Back(first)
}

// suggestionsPhone is suggestions for a phone.
func suggestionsPhone(p *phone) {
	p.Box(draw.Agent, "An agent", "suggests a fact, or reports a wrong answer")
	p.Down("")
	p.Box(draw.Plain, "Waiting", "The graph does not change. Nobody sees it as a fact.")
	p.Down("")
	p.Box(draw.People, "You decide")
	p.Branch(func() {
		p.Box(draw.Store, "Accepted", "In the graph, locked, with the agent's name on it.")
		p.Box(draw.Quiet, "Rejected", "No fact changes. It does not come back.")
	})
}

// alertsPhone is alerts for a phone.
func alertsPhone(p *phone) {
	p.Box(draw.Store, "Something changed", "A new version of a fact is in the version log.")
	p.Down("")
	p.Area("What kind of change?", func() {
		p.Box(draw.Agent, "Contradiction", "a newer source disagrees")
		p.Box(draw.Agent, "Ending", "its end date is near")
		p.Box(draw.Agent, "Change", "a new value or a new name")
	})
	p.Branch(func() {
		p.Box(draw.People, "Whoever watches it", "the entity, its class or a property")
		p.Box(draw.People, "Whoever confirmed it", "their word may be out of date")
		p.Box(draw.People, "Whoever owns it", "or has it assigned")
	})
}

// builds are the steps of an agent that builds the graph, up to what a person sees.
var builds = [][2]string{
	{"Reads a page", "one that is there, or one it adds"},
	{"Hands in facts", "each with the words that say it"},
}

// kept is what a person can do with a fact of an agent, and what follows.
var kept = [][2]string{
	{"You accept or correct it", "Yours and locked. Agents work around it."},
	{"You have no time", "It goes on counting, marked as not reviewed."},
}

// agentBuilds shows an agent that adds facts on its own, and what a person's word does to them.
func agentBuilds() *canvas {
	c := draw.New(960, 330, "An agent builds the graph on its own, and a person's word stays")
	agent := c.Area(30, 40, 230, 250, "Your agent")
	for i, b := range builds {
		c.Box(46, 84+float64(i)*98, 198, 82, draw.Agent, b[0], b[1])
	}
	c.Down("", pt{X: 145, Y: 166}, 182)
	live := c.Box(400, 109, 220, 112, draw.Store, "Live at once", "not reviewed yet, recorded as “Hermes, for Dana”")
	c.Across("quotes checked", agent.Right(0), live.X)
	for i, k := range kept {
		y := 40 + float64(i)*134
		tone := []draw.Tone{draw.People, draw.Plain}[i]
		box := c.Box(690, y, 240, 116, tone, k[0], k[1])
		c.Arrow("", live.Right(0), pt{X: 655, Y: 165}, pt{X: 655, Y: y + 58}, box.Left(0))
	}
	return c
}

// agentBuildsPhone is agentBuilds for a phone.
func agentBuildsPhone(p *phone) {
	p.Area("Your agent", func() {
		for _, b := range builds {
			p.Box(draw.Agent, b[0], b[1])
		}
	})
	p.Down("quotes checked")
	p.Box(draw.Store, "Live at once", "not reviewed yet, recorded as “Hermes, for Dana”")
	p.Branch(func() {
		p.Box(draw.People, kept[0][0], kept[0][1])
		p.Box(draw.Plain, kept[1][0], kept[1][1])
	})
}

// agentWays are what an agent does, what comes of it, and what is left for a person.
var agentWays = [][3]string{
	{"Asks", "It reads the graph and gets the sources with each answer.", "Nothing to do."},
	{"Suggests", "The graph does not change. The suggestion waits.", "You accept or reject it."},
	{"Changes", "It is live at once, under the agent's name.", "You can correct or undo it."},
}

// agentTones are the colours of what comes of it.
var agentTones = []draw.Tone{draw.Store, draw.Plain, draw.Store}

// agentWaysWide shows the three things an agent does and what is left for a person.
func agentWaysWide() *canvas {
	c := draw.New(960, 330, "An agent asks, suggests or changes")
	agent := c.Box(30, 127, 170, 76, draw.Agent, "Your agent", "its role decides")
	for i, w := range agentWays {
		y := 30 + float64(i)*96
		way := c.Box(260, y, 130, 78, draw.Agent, w[0])
		if i == 1 {
			c.Across("", agent.Right(0), way.X)
		} else {
			c.Arrow("", agent.Right(0), pt{X: 230, Y: 165}, pt{X: 230, Y: y + 39}, way.Left(0))
		}
		out := c.Box(450, y, 250, 78, agentTones[i], "", w[1])
		c.Across("", way.Right(0), out.X)
		you := c.Box(760, y, 170, 78, draw.People, "", w[2])
		c.Across("", out.Right(0), you.X)
	}
	return c
}

// agentWaysPhone is agentWaysWide for a phone.
func agentWaysPhone(p *phone) {
	p.Box(draw.Agent, "Your agent", "its role decides")
	p.Branch(func() {
		for i, w := range agentWays {
			p.Box(draw.Agent, w[0])
			p.Down("")
			p.Box(agentTones[i], "", w[1])
			p.Down("")
			p.Box(draw.People, "", w[2])
			p.Skip()
		}
	})
}

// agentChecks shows that a person's click and an agent's operation go through the same checks.
func agentChecks() *canvas {
	c := draw.New(960, 320, "A person and an agent go through the same checks")
	person := c.Box(30, 40, 200, 86, draw.People, "A person", "clicks on the workbench")
	agent := c.Box(30, 194, 200, 86, draw.Agent, "An agent", "runs an operation over MCP")
	door := c.Area(310, 30, 300, 260, "One door")
	for i, t := range [][2]string{
		{"Who is it?", "the token they came with"},
		{"May they?", "their role in the namespace"},
		{"Does it fit?", "limits and valid values"},
	} {
		c.Box(326, 70+float64(i)*72, 268, 60, draw.Plain, t[0], t[1])
	}
	c.Across("", person.Right(0), door.X)
	c.Across("", agent.Right(0), door.X)
	yes := c.Box(690, 40, 240, 86, draw.Store, "Done", "and kept under their name")
	no := c.Box(690, 194, 240, 86, draw.Quiet, "Refused", "with the reason")
	c.Across("", pt{X: door.X + door.W, Y: 83}, yes.X)
	c.Dashed("", pt{X: door.X + door.W, Y: 237}, no.Left(0))
	return c
}

// agentChecksPhone is agentChecks for a phone.
func agentChecksPhone(p *phone) {
	p.Pair(draw.Plain, []string{"A person", "clicks on the workbench"},
		[]string{"An agent", "runs an operation over MCP"})
	p.Down("")
	p.Area("One door", func() {
		p.Box(draw.Plain, "Who is it?", "the token they came with")
		p.Box(draw.Plain, "May they?", "their role in the namespace")
		p.Box(draw.Plain, "Does it fit?", "limits and valid values")
	})
	p.Branch(func() {
		p.Box(draw.Store, "Done", "and kept under their name")
		p.Box(draw.Quiet, "Refused", "with the reason")
	})
}

// The diagram of the prompts: from a file to what a model is sent.

// prompts shows where the words of a request to a model come from.
func prompts() *canvas {
	c := draw.New(960, 330, "From a file to a model")
	own := c.Box(30, 40, 260, 86, draw.Source, "Your folder", "only the prompts you changed, named in argus.yaml")
	built := c.Box(30, 200, 260, 86, draw.Store, "prompts/", "one file per prompt, built into Argus")
	pick := c.Box(400, 120, 200, 86, draw.Agent, "Argus starts", "yours wins, file by file")
	ask := c.Box(710, 120, 220, 86, draw.Agent, "A step asks a model", "Argus fills in {question}, {sources}")
	c.Arrow("", own.Right(0), pt{X: 345, Y: 83}, pt{X: 345, Y: 148}, pick.Left(-15))
	c.Arrow("", built.Right(0), pt{X: 345, Y: 243}, pt{X: 345, Y: 178}, pick.Left(15))
	c.Across("", pick.Right(0), ask.X)
	return c
}

// promptsPhone is prompts for a phone.
func promptsPhone(p *phone) {
	p.Box(draw.Store, "prompts/", "one file per prompt, built into Argus")
	p.Box(draw.Source, "Your folder", "only the prompts you changed, named in argus.yaml")
	p.Down("")
	p.Box(draw.Agent, "Argus starts", "yours wins, file by file")
	p.Down("")
	p.Box(draw.Agent, "A step asks a model", "Argus fills in {question}, {sources}")
}

// The diagrams of docs/pages/quality.html: what is measured, and the scores next to published ones.

// measured are the five things that are measured.
var measured = [][2]string{
	{"Ontology", "Did it find the right kinds and links?"},
	{"Facts", "Are they right, and are any missing?"},
	{"Logic", "Do they fit the ontology's rules?"},
	{"Receipts", "Does the quote really say it?"},
	{"Effort", "How much is left for a person to fix?"},
}

// tiers shows the five things that are measured.
func tiers() *canvas {
	c := draw.New(960, 320, "The five things that are measured")
	c.Shape(30, 30, 900, 62, draw.Source, "gold")
	c.Text(50, 67, draw.Strong, "Texts with known answers")
	c.Text(260, 67, draw.Body, "Argus never sees the answers. A test compares them with what it found.")
	for i, t := range measured {
		x := 30 + float64(i)*184
		c.Box(x, 134, 164, 96, draw.Agent, t[0], t[1])
		c.Down("", pt{X: x + 82, Y: 92}, 134)
		c.Down("", pt{X: x + 82, Y: 230}, 262)
	}
	c.Box(30, 262, 900, 36, draw.Store, "21 gates. If a hard one fails, the change is not merged.")
	return c
}

// benchmarks are the F1 scores of Argus and of the best comparable published system.
var benchmarks = []struct {
	name, what  string
	ours, other float64
}{
	{"Schema-Guided Dialogue", "values in a conversation", 0.812, 0.488},
	{"Text2KGBench", "facts from sentences", 0.417, 0.628},
	{"Re-DocRED", "links in documents", 0.267, 0.186},
	{"DialogRE", "links in a dialogue", 0.660, 0.749},
	{"LLMs4OL, MatOnto", "a hierarchy of materials", 0.586, 0.662},
	{"Schema-Guided Dialogue", "the ontology of a conversation", 0.6751, 0.8451},
}

// published compares Argus with the best comparable published result on each public benchmark.
func published() *canvas {
	c := draw.New(960, 470, "Argus next to the best comparable published result on public benchmarks")
	c.Bar(330, 34, 14, 14, draw.Agent)
	c.Text(352, 46, draw.Body, "Argus")
	c.Bar(430, 34, 14, 14, draw.Plain)
	c.Text(452, 46, draw.Body, "best published system that was not trained on the benchmark")
	for i, r := range benchmarks {
		y := 78 + float64(i)*62
		c.Text(30, y+16, draw.Strong, r.name)
		c.Text(30, y+36, draw.Small, r.what)
		for j, v := range []float64{r.ours, r.other} {
			c.Bar(330, y+float64(j)*22, v*520, 18, barTone(j))
			c.Text(338+v*520, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(330, 456, draw.Small, "F1 score, where 1.00 is perfect. Test methods differ, so read these as rough sizes.")
	return c
}

// tiersPhone is tiers for a phone.
func tiersPhone(p *phone) {
	p.Box(draw.Source, "Texts with known answers",
		"Argus never sees the answers. A test compares them with what it found.")
	p.Down("")
	for _, t := range measured {
		p.Box(draw.Agent, t[0], t[1])
	}
	p.Down("")
	p.Box(draw.Store, "21 gates. If a hard one fails, the change is not merged.")
}

// barTone is the colour of the bar of Argus, and then of the other system.
func barTone(bar int) draw.Tone {
	if bar == 0 {
		return draw.Agent
	}
	return draw.Plain
}

// publishedPhone is published for a phone.
func publishedPhone(p *phone) {
	r := p.Reserve(62)
	p.Bar(r.X+2, r.Y+2, 14, 14, draw.Agent)
	p.Text(r.X+24, r.Y+14, draw.Body, "Argus")
	p.Bar(r.X+2, r.Y+26, 14, 14, draw.Plain)
	p.Note(r.X+24, r.Y+38, r.W-24, draw.Body, "best published system that was not trained on the benchmark")
	for _, b := range benchmarks {
		r := p.Reserve(92)
		p.Text(r.X+2, r.Y+16, draw.Strong, b.name)
		p.Text(r.X+2, r.Y+36, draw.Small, b.what)
		for j, v := range []float64{b.ours, b.other} {
			y := r.Y + 46 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, barTone(j))
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, "F1 score, where 1.00 is perfect. Test methods differ, so read these as rough sizes.")
}

// agreements is how much two runs of discovery agree on the links between kinds, by the number of readings per run.
var agreements = []struct {
	name          string
	saas, insurer float64
}{
	{"1 reading", 0.75, 0.65}, {"2 readings", 0.86, 0.84}, {"3 readings", 0.93, 0.87}, {"4 readings", 0.93, 0.89},
}

const agreementsNote = "Agreement of two runs over the same calls, where 1.00 is the same links every time. " +
	"Argus takes 3."

// readingsAgree shows why discovery reads three times.
func readingsAgree() *canvas {
	c := draw.New(960, 340, "How much two runs agree, by the number of readings")
	c.Bar(230, 34, 14, 14, draw.Agent)
	c.Text(252, 46, draw.Body, "software vendor")
	c.Bar(400, 34, 14, 14, draw.Plain)
	c.Text(422, 46, draw.Body, "insurer")
	for i, r := range agreements {
		y := 78 + float64(i)*58
		c.Text(30, y+25, draw.Strong, r.name)
		for j, v := range []float64{r.saas, r.insurer} {
			c.Bar(230, y+float64(j)*22, v*620, 18, barTone(j))
			c.Text(238+v*620, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(230, 326, draw.Small, agreementsNote)
	return c
}

// readingsAgreePhone is readingsAgree for a phone.
func readingsAgreePhone(p *phone) {
	r := p.Reserve(28)
	p.Bar(r.X+2, r.Y+2, 14, 14, draw.Agent)
	p.Text(r.X+24, r.Y+14, draw.Body, "software vendor")
	p.Bar(r.X+162, r.Y+2, 14, 14, draw.Plain)
	p.Text(r.X+184, r.Y+14, draw.Body, "insurer")
	for _, b := range agreements {
		r := p.Reserve(76)
		p.Text(r.X+2, r.Y+16, draw.Strong, b.name)
		for j, v := range []float64{b.saas, b.insurer} {
			y := r.Y + 26 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, barTone(j))
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, agreementsNote)
}

// The diagrams of how a search is put in order, and of what stands in for a model.

// reordered are three things a search found, in its order, and the place the reranker gives each.
var reordered = []struct {
	text string
	to   int
	tone draw.Tone
}{
	{"Acme Corp", 1, draw.Plain},
	{"Summit costs 40 dollars", 2, draw.Plain},
	{"Acme Corp subscribes to Summit", 0, draw.Store},
}

// walked are the things that a walk from Artemis III reaches, by the number of links.
var walked = []struct {
	far    string
	things []string
}{
	{"What you named", []string{"Artemis III"}},
	{"1 link away", []string{"Orion", "SpaceX"}},
	{"2 links away", []string{"Lockheed Martin", "Starship"}},
	{"3 links away", []string{"X-59", "Starlink"}},
}

// walkKnobs are the other controls of the walk, and what each does.
var walkKnobs = [][2]string{
	{"Links out of each thing", "how many arrows leave each box"},
	{"Things to start from", "how many of the names you wrote"},
	{"Being close counts", "near results move up"},
}

// searchWalk shows a walk that follows two links, and what it leaves out.
func searchWalk() *canvas {
	c := draw.New(960, 400, "The search walks the graph from what you named, as far as you let it")
	c.Area(16, 54, 684, 206, "Links to follow: 2")
	for i, step := range walked {
		x, tone := 30+float64(i)*234, draw.Store
		c.Text(x, 34, draw.Heading, step.far)
		if i == 0 {
			tone = draw.People
		}
		if i == 3 {
			tone = draw.Quiet
		}
		for j, name := range step.things {
			y := 98 + float64(j)*84
			if i == 0 {
				y = 140
			}
			c.Box(x, y, 188, 54, tone, name)
			if i > 1 {
				c.Across("", pt{X: x - 46, Y: y + 27}, x)
			}
		}
	}
	for _, y := range []float64{125, 209} {
		c.Arrow("", pt{X: 218, Y: 167}, pt{X: 241, Y: 167}, pt{X: 241, Y: y}, pt{X: 264, Y: y})
	}
	for i, k := range walkKnobs {
		c.Box(30+float64(i)*302, 300, 286, 76, draw.Agent, k[0], k[1])
	}
	return c
}

// searchWalkPhone is searchWalk for a phone.
func searchWalkPhone(p *phone) {
	p.Say(draw.Strong, "Links to follow: 2")
	for i, step := range walked {
		tone := draw.Store
		if i == 0 {
			tone = draw.People
		} else {
			p.Down("")
		}
		if i == 3 {
			tone = draw.Quiet
		}
		p.Area(step.far, func() {
			for _, name := range step.things {
				p.Box(tone, name)
			}
		})
	}
	for _, k := range walkKnobs {
		p.Box(draw.Agent, k[0], k[1])
	}
}

// outcomes are what comes back when the time is over, by what was still running then.
var outcomes = [][3]string{
	{"The index is being built", "An error that says so", "The building goes on, for the next search"},
	{"Postgres is searching", "An error that says so", "The query is stopped in the database"},
	{"A model ranks the results", "The results, in the order they had", "The call to the model is stopped"},
	{"A model writes the answer", "The answer by rules, with a note", "The call to the model is stopped"},
}

// timeLimit shows what comes back at the end of the time.
func timeLimit() *canvas {
	c := draw.New(960, 420, "When the time is over, the work stops and you get the best there is")
	for i, h := range []string{"The time is over while", "You get", "And behind it"} {
		c.Text(30+float64(i)*310, 38, draw.Heading, h)
	}
	for i, o := range outcomes {
		y := 58 + float64(i)*90
		from := c.Box(30, y, 270, 70, draw.Agent, o[0])
		to := c.Box(340, y, 270, 70, outcomeTone(i), o[1])
		c.Across("", from.Right(0), to.X)
		last := c.Box(650, y, 280, 70, draw.Quiet, o[2])
		c.Across("", to.Right(0), last.X)
	}
	return c
}

// outcomeTone marks what still brings a result.
func outcomeTone(i int) draw.Tone {
	if i < 2 {
		return draw.Quiet
	}
	return draw.Store
}

// timeLimitPhone is timeLimit for a phone.
func timeLimitPhone(p *phone) {
	p.Say(draw.Heading, "The time is over while")
	for i, o := range outcomes {
		p.Card(outcomeTone(i), o[0], [2]string{"You get", o[1]}, [2]string{"And behind it", o[2]})
	}
}

// rerankers are the algorithms that can order results: the name, what comes first, and what it needs.
var rerankers = [][3]string{
	{"words", "what covers the question", "no model"},
	{"none", "keeps the order", "no model"},
	{"diverse", "new things before repeats", "no model"},
	{"near", "few links away", "no model"},
	{"model", "what a model prefers", "a model, else words"},
	{"service", "what your service prefers", "a service, else words"},
}

// reranker follows a question from the search methods over one joined list to the order people see.
func reranker() *canvas {
	c := draw.New(960, 500, "The reranker puts what the search found in the best order for the question")
	c.Box(30, 30, 900, 50, draw.People, "“Which plan does Acme Corp subscribe to?”")
	c.Text(30, 116, draw.Heading, "The search found")
	c.Text(620, 116, draw.Heading, "People see")
	c.Area(400, 132, 160, 190, "Reranker")
	c.Note(414, 188, 132, draw.Body, "Reads the question next to every result.")
	for i, r := range reordered {
		y := 132 + float64(i)*66
		b := c.Box(30, y, 310, 54, r.tone, r.text)
		c.Across("", b.Right(0), 400)
		to := c.Box(620, 132+float64(r.to)*66, 310, 54, r.tone, r.text)
		c.Across("", pt{X: 560, Y: to.Y + 27}, to.X)
	}
	c.Text(30, 366, draw.Strong, "Pick one. If it fails, the search keeps its own order.")
	for i, r := range rerankers {
		c.Box(30+float64(i)*151, 384, 145, 96, rerankTone(r), r[0], r[1])
	}
	return c
}

// rerankTone marks what runs without a model.
func rerankTone(r [3]string) draw.Tone {
	if r[2] == "no model" {
		return draw.Agent
	}
	return draw.Quiet
}

// rerankerPhone is reranker for a phone.
func rerankerPhone(p *phone) {
	p.Box(draw.People, "“Which plan does Acme Corp subscribe to?”")
	p.Down("")
	p.Area("The search found", func() {
		for _, r := range reordered {
			p.Box(r.tone, r.text)
		}
	})
	p.Down("")
	p.Box(draw.Agent, "Reranker", "Reads the question next to every result.")
	p.Down("")
	p.Area("People see", func() {
		for to := range reordered {
			for _, r := range reordered {
				if r.to == to {
					p.Box(r.tone, r.text)
				}
			}
		}
	})
	p.Say(draw.Strong, "Pick one. If it fails, the search keeps its own order.")
	for _, r := range rerankers {
		p.Card(rerankTone(r), r[0], [2]string{"First", r[1]}, [2]string{"Needs", r[2]})
	}
}

// standIns are the steps that can ask a model, and what runs when there is none.
var standIns = [][3]string{
	{"Read texts", "understands free wording", "patterns and word lists"},
	{"End old facts", "judges unclear wording", "phrases such as “moved from”"},
	{"Summarise", "writes the sentences", "fixed sentences, same citations"},
	{"Search", "finds similar meanings", "finds similar spellings"},
	{"Order results", "scores the first 20", "compares the words"},
	{"Answer", "words the answer", "fixed wording, same facts and quotes"},
	{"Grade answers", "judges free text", "checks facts, gaps and queries"},
	{"Group documents", "by meaning, with names", "by shared words, a field or a subject"},
	{"File by subject", "reads what words miss", "by the words of each subject"},
}

// What has no rules, and what happens there.
const (
	withoutRules     = "Two actions of automations and the labels of clusters have no rules"
	withoutRulesText = "They say that no model is switched on. Everything else goes on."
)

// withoutModel puts each step next to the rules that stand in for the model.
func withoutModel() *canvas {
	c := draw.New(960, 720, "Every step from a file to an answer has rules that need no model")
	c.Text(30, 48, draw.Heading, "Step")
	c.Text(220, 48, draw.Heading, "A model")
	c.Text(570, 48, draw.Heading, "Without one, rules")
	for i, s := range standIns {
		y := 64 + float64(i)*60
		c.Text(30, y+31, draw.Strong, s[0])
		a := c.Box(220, y, 270, 50, draw.Quiet, "", s[1])
		b := c.Box(570, y, 360, 50, draw.Agent, "", s[2])
		c.Across("", a.Right(0), b.X)
	}
	c.Box(30, 620, 900, 74, draw.Plain, withoutRules, withoutRulesText)
	return c
}

// withoutModelPhone is withoutModel for a phone.
func withoutModelPhone(p *phone) {
	p.Say(draw.Small, "What a model does at each step, and which rules do it without one")
	for _, s := range standIns {
		p.Card(draw.Agent, s[0], [2]string{"A model", s[1]}, [2]string{"Without one, rules", s[2]})
	}
	p.Box(draw.Plain, withoutRules, withoutRulesText)
}

// packages are the layers of the code from the top, each with its packages. A layer imports only what is below it.
var packages = []struct {
	name, text string
	tone       draw.Tone
	parts      [][2]string
}{
	{"Start", "the binary, the library", draw.Plain, [][2]string{{"cmd/argus", ""}, {"server", ""}}},
	{"Put together", "one process of all parts", draw.Plain, [][2]string{{"core", "opens and wires"},
		{"rest", "only HTTP"}, {"operations", "for agents"}, {"demo", "sample data"}}},
	{"Use facts", "never change them", draw.Agent, [][2]string{{"answers", "search, ask, live documents"},
		{"automation", "alerts and rules"}}},
	{"Hold facts", "", draw.Agent, [][2]string{{"knowledge", "facts, extraction, review"}}},
	{"Below facts", "do not know each other", draw.Agent, [][2]string{{"ontology", "classes and their rules"},
		{"documents", "sources, records, topics"}}},
	{"Below all", "for every domain", draw.Store, [][2]string{{"people", "who may do what"},
		{"namespaces", "and their settings"}, {"llmgateway", "the way to models"}}},
	{"Tools", "know no domain", draw.Store, [][2]string{{"kit", "database, jobs, algorithms"},
		{"ports", "what a host can plug in"}}},
}

// packageLayers shows which package may import which.
func packageLayers() *canvas {
	c := draw.New(960, 842, "The packages of core: each layer imports only what is below it")
	for i, l := range packages {
		y := 30 + float64(i)*114
		c.Area(30, y, 900, 98, "")
		c.Text(46, y+38, draw.Strong, l.name)
		c.Text(46, y+58, draw.Small, l.text)
		w := (660 - float64(len(l.parts)-1)*12) / float64(len(l.parts))
		for j, p := range l.parts {
			c.Box(254+float64(j)*(w+12), y+11, w, 76, l.tone, p[0], lines(p[1])...)
		}
		if i > 0 {
			c.Down("", pt{X: 130, Y: y - 16}, y)
		}
	}
	return c
}

// lines is a text as the lines of a box, none for an empty one.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return []string{text}
}

// packageLayersPhone is packageLayers for a phone.
func packageLayersPhone(p *phone) {
	for i, l := range packages {
		if i > 0 {
			p.Down("may import")
		}
		p.Area(l.name, func() {
			if l.text != "" {
				p.Say(draw.Small, l.text)
			}
			for _, x := range l.parts {
				p.Box(l.tone, x[0], lines(x[1])...)
			}
		})
	}
}

// The diagrams of the ways to help a model read: what a prompt gets for one text, and a class tree built in blocks.

// readingHelps are what can be put next to a text: the parameter, what it adds and where that comes from.
var readingHelps = [][3]string{
	{"parameter examples", "Similar sentences with their facts", "from facts that people confirmed"},
	{"parameter relations", "The closest properties in full", "the others by name"},
	{"parameter questions", "Questions the text answers", "from a first look at the text"},
}

// readingDiagram shows one text on its way to facts, with the three additions to the prompt and the repair behind it.
func readingDiagram() *canvas {
	c := draw.New(960, 470, "What a model sees next to a text, and what happens to a fact that does not fit")
	text := c.Box(30, 60, 200, 270, draw.Source, "A new text", "The Oresund Bridge was finished in 1999.")
	c.Area(280, 24, 330, 342, "The prompt")
	for i, h := range readingHelps {
		c.Box(296, 60+float64(i)*98, 298, 86, draw.Agent, h[1], h[2], h[0])
	}
	read := c.Box(690, 60, 240, 86, draw.Agent, "The model reads", "facts with their quotes")
	fits := c.Box(690, 196, 240, 70, draw.Plain, "Does it fit the ontology?")
	c.Across("", text.Right(0), 280)
	c.Across("", pt{X: 610, Y: 103}, read.X)
	c.Down("", read.Bottom(0), fits.Y)
	kept := c.Box(690, 376, 240, 66, draw.Store, "The graph")
	c.Down("yes", fits.Bottom(60), kept.Y)
	mend := c.Box(296, 382, 298, 66, draw.Agent, "Repair", "turn it around, or pick what fits")
	c.Arrow("no", pt{X: 730, Y: 266}, pt{X: 730, Y: 330}, pt{X: 650, Y: 330}, pt{X: 650, Y: 400}, pt{X: 594, Y: 400})
	c.Across("", pt{X: mend.X + 298, Y: 428}, kept.X)
	return c
}

// readingDiagramPhone is readingDiagram for a phone.
func readingDiagramPhone(p *phone) {
	p.Box(draw.Source, "A new text", "The Oresund Bridge was finished in 1999.")
	p.Down("")
	p.Area("The prompt", func() {
		for _, h := range readingHelps {
			p.Box(draw.Agent, h[1], h[2], h[0])
		}
	})
	p.Down("")
	p.Box(draw.Agent, "The model reads", "facts with their quotes")
	p.Down("")
	p.Box(draw.Plain, "Does it fit the ontology?")
	p.Down("no")
	p.Box(draw.Agent, "Repair", "turn it around, or pick what fits")
	p.Down("yes, or once repaired")
	p.Box(draw.Store, "The graph")
}

// The drawing of what the ways to help a model read do to the scores of public benchmarks. It is in
// docs/pages/algorithms.html.

// helped are the scores without and with one parameter: the parameter, the texts it was tried on, then both scores.
var helped = [3]struct {
	name, what    string
	without, with float64
}{
	{"examples=6", "Text2KGBench, test", 0.458, 0.557},
	{"questions=true", "Text2KGBench, dev", 0.535, 0.538},
	{"relations=20", "Re-DocRED, dev", 0.188, 0.189},
}

const helpedNote = "F1, where 1.00 is every right answer and no wrong one. One run each."

// readingScores compares the scores without and with each parameter.
func readingScores() *canvas {
	c := draw.New(960, 296, "Solved examples raise the score, the other parameters do not")
	c.Bar(30, 34, 14, 14, draw.Plain)
	c.Text(52, 46, draw.Body, "without the parameter")
	c.Bar(250, 34, 14, 14, draw.Agent)
	c.Text(272, 46, draw.Body, "with it")
	for i, r := range helped {
		y := 76 + float64(i)*64
		c.Text(30, y+18, draw.Strong, r.name)
		c.Text(30, y+38, draw.Small, r.what)
		for j, v := range [2]float64{r.without, r.with} {
			c.Bar(230, y+float64(j)*22, v*640, 18, [2]draw.Tone{draw.Plain, draw.Agent}[j])
			c.Text(238+v*640, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(230, 280, draw.Small, helpedNote)
	return c
}

// readingScoresPhone is readingScores for a phone.
func readingScoresPhone(p *phone) {
	r := p.Reserve(52)
	for i, s := range [2]string{"without the parameter", "with it"} {
		y := r.Y + 2 + float64(i)*24
		p.Bar(r.X+2, y, 14, 14, [2]draw.Tone{draw.Plain, draw.Agent}[i])
		p.Text(r.X+24, y+12, draw.Body, s)
	}
	for _, g := range helped {
		r := p.Reserve(94)
		p.Text(r.X+2, r.Y+16, draw.Strong, g.name)
		p.Text(r.X+2, r.Y+36, draw.Small, g.what)
		for j, v := range [2]float64{g.without, g.with} {
			y := r.Y + 46 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, [2]draw.Tone{draw.Plain, draw.Agent}[j])
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, helpedNote)
}

// The drawings of docs/pages/records.html: what becomes of a record, how kinds are found, what goes to the graph, and
// what happens when a record changes.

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

// recordItem is why the items of a list are things of their own.
const recordItem = "The version belongs to neither of the two alone, so it stands on the thing between them."

// recordItems shows a list of two objects that become things of their own.
func recordItems() *canvas {
	c := draw.New(960, 420, "Each item of the list keeps its values together")
	c.Text(30, 44, draw.Heading, "One record")
	c.Box(30, 62, 250, 58, draw.Source, "A vulnerability", "cve: CVE-2099-0001")
	one := c.Box(30, 146, 250, 78, draw.Source, "affected[0]", "package.name: alphalib", "fixed: 1.4.2")
	two := c.Box(30, 250, 250, 78, draw.Source, "affected[1]", "package.name: betalib", "fixed: 2.0.1")
	c.Area(340, 30, 590, 320, "The graph")
	c.Box(360, 66, 550, 58, draw.Store, "CVE-2099-0001, a Vulnerability", "affected: alphalib, betalib")
	first := c.Box(360, 146, 270, 78, draw.Agent, "CVE-2099-0001, alphalib", "an Affected package", "fixed: 1.4.2")
	second := c.Box(360, 250, 270, 78, draw.Agent, "CVE-2099-0001, betalib", "an Affected package", "fixed: 2.0.1")
	alpha := c.Box(740, 146, 170, 78, draw.Store, "alphalib", "a Package")
	beta := c.Box(740, 250, 170, 78, draw.Store, "betalib", "a Package")
	c.Across("", one.Right(0), first.X)
	c.Across("", two.Right(0), second.X)
	c.Across("package", first.Right(0), alpha.X)
	c.Across("package", second.Right(0), beta.X)
	c.Box(30, 370, 900, 38, draw.Plain, recordItem)
	return c
}

// recordItemsPhone is recordItems for a phone.
func recordItemsPhone(p *phone) {
	p.Area("One record", func() {
		p.Box(draw.Source, "affected[0] of CVE-2099-0001", "package.name: alphalib", "fixed: 1.4.2")
		p.Skip()
		p.Box(draw.Source, "affected[1]", "package.name: betalib", "fixed: 2.0.1")
	})
	p.Down("")
	p.Area("The graph", func() {
		p.Box(draw.Store, "CVE-2099-0001", "a Vulnerability")
		p.Down("affected")
		p.Box(draw.Agent, "CVE-2099-0001, alphalib", "an Affected package", "fixed: 1.4.2")
		p.Down("package")
		p.Box(draw.Store, "alphalib", "a Package")
		p.Skip()
		p.Say(draw.Small, "CVE-2099-0001, betalib is another one, fixed: 2.0.1.")
	})
	p.Box(draw.Plain, recordItem)
}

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

// The diagrams of docs/pages/entities-and-facts.html: how a name with a number or a code
// becomes one of many things of a class, and how many of them are shown.

// refKinds sets what a source says beside what the graph makes of it.
func refKinds() *canvas {
	c := draw.New(960, 400, "A name with a number is one thing of a class. A code nobody talks about is text.")
	rows := []struct {
		tone                draw.Tone
		said, note, is, why string
	}{
		{draw.Store, "#incident-123, INC-123", "two ways to write it",
			"One Incident", "joined, because number and kind agree"},
		{draw.Store, "#incident-124", "another number",
			"Another Incident", "never joined with 123, however alike"},
		{draw.Store, "device 3f2a91c4-77de", "a code people talk about",
			"One Device", "the word before it says what it is"},
		{draw.Quiet, "trace 9f86d081884c", "a code nobody says a thing about",
			"Text of the source", "found by search, no entity"},
	}
	c.Text(30, 36, draw.Heading, "What a source says")
	c.Text(530, 36, draw.Heading, "What the graph holds")
	for i, r := range rows {
		y := 56 + float64(i)*84
		from := c.Box(30, y, 370, 62, draw.Source, r.said, r.note)
		c.Box(530, y, 400, 62, r.tone, r.is, r.why)
		c.Across("", from.Right(0), 530)
	}
	return c
}

// refKindsPhone is refKinds for a phone.
func refKindsPhone(p *phone) {
	p.Say(draw.Body, "What a source says, and what the graph holds.")
	p.Box(draw.Source, "#incident-123, INC-123", "two ways to write it")
	p.Down("")
	p.Box(draw.Store, "One Incident", "joined, because number and kind agree")
	p.Skip()
	p.Box(draw.Source, "#incident-124", "another number")
	p.Down("")
	p.Box(draw.Store, "Another Incident", "never joined with 123, however alike")
	p.Skip()
	p.Box(draw.Source, "device 3f2a91c4-77de", "a code people talk about")
	p.Down("")
	p.Box(draw.Store, "One Device", "the word before it says what it is")
	p.Skip()
	p.Box(draw.Source, "trace 9f86d081884c", "a code nobody says a thing about")
	p.Down("")
	p.Box(draw.Quiet, "Text of the source", "found by search, no entity")
}

// refFold draws the same incidents one by one and as one node.
func refFold() *canvas {
	c := draw.New(960, 380, "Many incidents are one node on the screen until you open it")
	c.Text(30, 36, draw.Heading, "What is stored")
	c.Text(560, 36, draw.Heading, "What you see first")
	for i, name := range []string{"#incident-123", "#incident-124", "#incident-125"} {
		c.Box(30, 60+float64(i)*66, 180, 46, draw.Store, name)
	}
	c.Text(30, 284, draw.Small, "to #incident-462")
	service := c.Box(310, 126, 150, 46, draw.Store, "Checkout")
	for i := range 3 {
		y := 83 + float64(i)*66
		c.Arrow("", pt{X: 210, Y: y}, pt{X: 260, Y: y}, pt{X: 260, Y: 149}, pt{X: service.X, Y: 149})
	}
	many := c.Box(560, 126, 170, 46, draw.Agent, "Incident (340)")
	c.Box(800, 126, 130, 46, draw.Store, "Checkout")
	c.Across("", many.Right(0), 800)
	c.Note(560, 210, 370, draw.Body, "Open it to see them one by one. Each keeps its own facts, sources and history.")
	c.Text(30, 350, draw.Small, "Nothing is dropped. Search, Ask and exports always work on every single one.")
	return c
}

// refFoldPhone is refFold for a phone.
func refFoldPhone(p *phone) {
	p.Say(draw.Heading, "What is stored")
	p.Box(draw.Store, "#incident-123", "affects Checkout")
	p.Box(draw.Store, "#incident-124", "affects Checkout")
	p.Say(draw.Small, "and #incident-125 to 462")
	p.Skip()
	p.Say(draw.Heading, "What you see first")
	p.Box(draw.Agent, "Incident (340)")
	p.Down("affects")
	p.Box(draw.Store, "Checkout")
	p.Say(draw.Body, "Open it to see them one by one. Each keeps its own facts, sources and history.")
	p.Say(draw.Small, "Nothing is dropped. Search, Ask and exports always work on every single one.")
}

// The diagrams of Reflect, and of the options a question can have.

// looks are the kinds of sources Reflect starts from.
var looks = [][2]string{
	{"Summaries", "of the things you name"},
	{"Logic", "what follows from facts"},
	{"Passages", "of the documents"},
	{"Facts", "with their quotes"},
}

// reflectSearches are the tools of the model.
var reflectSearches = [][2]string{
	{"Search facts", "also in a period"},
	{"Search passages", "for what is no fact"},
	{"Read one entity", "all that is known"},
	{"Read around a source", "the text beside it"},
}

// reflectSays are the statements of an answer: the sentence, its mark, and when it is used.
var reflectSays = [][3]string{
	{"Globex left Slack in June. [1]", "stated", "a source says it"},
	{"The price was the likely reason. [2] [3]", "concluded", "worked out from its sources"},
	{"Who decided it is not known.", "missing", "nothing found says it"},
}

const (
	reflectQuestion = "“Why did Globex leave Slack?”"
	reflectAgain    = "Up to 6 rounds. Then it has to answer."
	reflectWall     = "Every search keeps to the two dates of the question, whatever the model asks for."
)

// reflects follows a question through the first look, the rounds and the marked answer.
func reflects() *canvas {
	c := draw.New(960, 640, "Reflect searches several times before it answers")
	c.Box(30, 30, 900, 50, draw.People, reflectQuestion)
	c.Text(30, 118, draw.Heading, "1. Argus takes a first look")
	for i, s := range looks {
		c.Box(30+float64(i)*230, 134, 210, 70, draw.Store, s[0], s[1])
	}
	c.Down("", pt{X: 480, Y: 204}, 236)
	c.Area(30, 236, 900, 176, "2. A model searches, reads and searches again")
	for i, s := range reflectSearches {
		c.Box(50+float64(i)*218, 284, 206, 70, draw.Agent, s[0], s[1])
	}
	c.Text(50, 388, draw.Small, reflectAgain+" "+reflectWall)
	c.Down("", pt{X: 480, Y: 412}, 444)
	c.Text(30, 466, draw.Heading, "3. The answer")
	for i, s := range reflectSays {
		y := 480 + float64(i)*50
		c.Box(30, y, 480, 42, draw.Plain, s[0])
		c.Text(540, y+26, draw.Strong, s[1])
		c.Text(660, y+26, draw.Body, s[2])
	}
	return c
}

// reflectsPhone is reflects for a phone.
func reflectsPhone(p *phone) {
	p.Box(draw.People, reflectQuestion)
	p.Down("")
	p.Area("1. Argus takes a first look", func() {
		for _, s := range looks {
			p.Box(draw.Store, s[0], s[1])
		}
	})
	p.Down("")
	p.Area("2. A model searches, reads and searches again", func() {
		for _, s := range reflectSearches {
			p.Box(draw.Agent, s[0], s[1])
		}
	})
	p.Say(draw.Small, reflectAgain+" "+reflectWall)
	p.Down("")
	p.Area("3. The answer", func() {
		for _, s := range reflectSays {
			p.Card(draw.Plain, s[0], [2]string{s[1], s[2]})
		}
	})
}

// overviewGroups are the groups of the drawn overview: the name, what it counts, and its best source.
var overviewGroups = [][3]string{
	{"Blue Origin, SpaceX", "9 facts, 31 passages", "“NASA Names Companies to Develop Human Landers” [1]"},
	{"Axiom Space", "3 facts, 12 passages", "“Axiom Space will deliver the moonwalking system” [2]"},
	{"payload, lunar, science", "8 passages", "“Five companies can now bid on deliveries” [3]"},
}

const (
	overviewQuestion = "“What do the releases say about companies?”"
	overviewTop      = "Read 12 facts and 51 passages from 40 documents, in 3 groups."
)

// overviews follows a broad question through a wide search and the groups made of it to the answer.
func overviews() *canvas {
	c := draw.New(960, 500, "An overview reads many sources and shows them in groups")
	c.Box(30, 30, 900, 50, draw.People, overviewQuestion)
	c.Text(30, 118, draw.Heading, "1. Read much, not only the best few")
	c.Box(30, 134, 440, 70, draw.Store, "Up to 100 facts", "by words and by meaning")
	c.Box(490, 134, 440, 70, draw.Store, "Up to 100 passages", "by words and by meaning")
	c.Down("", pt{X: 480, Y: 204}, 236)
	c.Box(30, 236, 900, 70, draw.Agent, "2. Put what is alike into groups",
		"On the spot, for this question. Nothing is stored and no model is called.")
	c.Down("", pt{X: 480, Y: 306}, 338)
	c.Area(30, 338, 900, 142, "3. The answer")
	c.Text(50, 388, draw.Body, overviewTop)
	for i, g := range overviewGroups {
		y := 412 + float64(i)*24
		c.Text(50, y, draw.Strong, g[0])
		c.Text(260, y, draw.Body, g[1])
		c.Text(450, y, draw.Body, g[2])
	}
	return c
}

// overviewsPhone is overviews for a phone.
func overviewsPhone(p *phone) {
	p.Box(draw.People, overviewQuestion)
	p.Down("")
	p.Area("1. Read much, not only the best few", func() {
		p.Box(draw.Store, "Up to 100 facts", "by words and by meaning")
		p.Box(draw.Store, "Up to 100 passages", "by words and by meaning")
	})
	p.Down("")
	p.Box(draw.Agent, "2. Put what is alike into groups",
		"On the spot, for this question. Nothing is stored and no model is called.")
	p.Down("")
	p.Area("3. The answer", func() {
		p.Say(draw.Body, overviewTop)
		for _, g := range overviewGroups {
			p.Card(draw.Plain, g[0], [2]string{g[1], g[2]})
		}
	})
}

// themeBroad are the broad themes of an example, each with the finer ones inside it.
var themeBroad = []struct {
	name, size string
	fine       [][2]string
}{
	{"Artemis II, NASA and Reid Wiseman", "17 entities", [][2]string{{"Artemis II and its crew", "6 entities"},
		{"NASA and its people", "8 entities"}, {"Artemis I, SLS and Pad 39B", "3 entities"}}},
	{"Artemis III, Blue Origin and SpaceX", "9 entities", [][2]string{{"No finer one", "9 are few enough"}}},
}

// themeLinks are facts that link entities, which themes are made of.
var themeLinks = []string{"Reid Wiseman commands Artemis II", "Artemis II flew on SLS", "SpaceX builds for Artemis III"}

// themeLevels goes from the facts between entities to broad themes and the finer ones inside them.
func themeLevels() *canvas {
	c := draw.New(960, 470, "Facts link entities, close ones form a theme, and large themes split into finer ones")
	c.Text(30, 44, draw.Heading, "Facts")
	c.Text(336, 44, draw.Heading, "Broadest themes")
	c.Text(670, 44, draw.Heading, "Finer themes inside")
	one := c.Box(340, 142, 270, 80, draw.Agent, themeBroad[0].name, themeBroad[0].size)
	two := c.Box(340, 346, 270, 80, draw.Agent, themeBroad[1].name, themeBroad[1].size)
	for i, l := range themeLinks {
		b := c.Box(30, 78+float64(i)*136+float64(i/2)*8, 240, 56, draw.Source, l)
		to := one.Left(float64(i*24 - 12))
		if i == 2 {
			to = two.Left(0)
		}
		c.Rule(b.Right(0), to)
	}
	for i, f := range themeBroad[0].fine {
		b := c.Box(680, 62+float64(i)*88, 250, 72, draw.Store, f[0], f[1])
		c.Rule(one.Right(float64(i*20-20)), b.Left(0))
	}
	last := themeBroad[1].fine[0]
	b := c.Box(680, 350, 250, 72, draw.Plain, last[0], last[1])
	c.Rule(two.Right(0), b.Left(0))
	return c
}

// themeLevelsPhone is themeLevels for a phone.
func themeLevelsPhone(p *phone) {
	p.Area("Facts", func() {
		for _, l := range themeLinks {
			p.Box(draw.Source, l)
		}
	})
	p.Down("")
	p.Say(draw.Heading, "Broadest themes")
	for _, t := range themeBroad {
		p.Box(draw.Agent, t.name, t.size)
	}
	p.Down("")
	p.Say(draw.Heading, "Finer themes inside")
	for i, t := range themeBroad {
		for _, f := range t.fine {
			p.Box([]draw.Tone{draw.Store, draw.Plain}[i], f[0], f[1])
		}
	}
}

// themeScores are the partial answers of an example: the theme, its score, and what becomes of it.
var themeScores = [][3]string{
	{"Artemis III, Blue Origin and SpaceX", "100", "goes first"},
	{"Dynetics and its landing system", "12", "goes second"},
	{"Photos taken at KSC", "0", "left out"},
}

// themeAnswer shows the two stages of an answer from themes.
func themeAnswer() *canvas {
	c := draw.New(960, 480, "Every theme gives a partial answer with a score, and the best ones are joined")
	c.Box(30, 30, 900, 50, draw.People, "“What do the releases say about companies and contracts?”")
	c.Down("", pt{X: 480, Y: 80}, 112)
	c.Area(30, 112, 900, 220, "1. Every theme of one level answers on its own, with a score from 0 to 100")
	for i, t := range themeScores {
		y := 154 + float64(i)*58
		kind := draw.Agent
		if i == 2 {
			kind = draw.Plain
		}
		c.Box(50, y, 560, 46, kind, t[0])
		c.Text(640, y+28, draw.Strong, "Score "+t[1])
		c.Text(760, y+28, draw.Body, t[2])
	}
	c.Down("", pt{X: 480, Y: 332}, 364)
	c.Box(30, 364, 900, 86, draw.Store, "2. The best partial answers, joined",
		"Each with its theme, its score and numbered sources")
	return c
}

// themeAnswerPhone is themeAnswer for a phone.
func themeAnswerPhone(p *phone) {
	p.Box(draw.People, "“What do the releases say about companies and contracts?”")
	p.Down("")
	p.Area("1. Every theme of one level answers on its own, with a score from 0 to 100", func() {
		for i, t := range themeScores {
			kind := draw.Agent
			if i == 2 {
				kind = draw.Plain
			}
			p.Box(kind, t[0], "Score "+t[1], t[2])
		}
	})
	p.Down("")
	p.Box(draw.Store, "2. The best partial answers, joined", "Each with its theme, its score and numbered sources")
}

// themeSteps are what happens when somebody reads the themes.
var themeSteps = []struct {
	kind  draw.Tone
	lines []string
}{
	{draw.People, []string{"Somebody reads themes", "on the screen, in Ask, or an agent"}},
	{draw.Agent, []string{"Did a fact change?", "one look at the newest change"}},
	{draw.Agent, []string{"Find the themes again", "in memory, from where they were"}},
	{draw.Store, []string{"Keep what differs", "ordinary rows in Postgres"}},
}

// themeUpkeep follows a read through the check for changes to the kept themes.
func themeUpkeep() *canvas {
	c := draw.New(960, 210, "Themes are found again on the first read after a change, and kept as rows")
	for i, s := range themeSteps {
		x := 30 + float64(i)*232
		b := c.Box(x, 40, 204, 96, s.kind, s.lines[0], s.lines[1:]...)
		if i > 0 {
			c.Arrow("", pt{X: x - 28, Y: 88}, b.Left(0))
		}
	}
	c.Text(262, 172, draw.Body, "No change: read the kept themes, at once.")
	return c
}

// themeUpkeepPhone is themeUpkeep for a phone.
func themeUpkeepPhone(p *phone) {
	for i, s := range themeSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.kind, s.lines[0], s.lines[1:]...)
		if i == 1 {
			p.Say(draw.Body, "No change: read the kept themes, at once.")
		}
	}
}

// askChoices are the groups of options, what is in each, and what holds without them.
var askChoices = [][3]string{
	{"Who answers", "rules, a model, Reflect, an overview, or themes", "rules"},
	{"What it may rest on", "facts, passages, summaries, logic, facts held for review",
		"facts, passages where they help"},
	{"How much", "facts, passages, rounds, a budget in tokens or dollars", "a few of the best, no budget"},
	{"How it searches", "links to follow, what counts how much, the order", "the settings"},
	{"Which time", "a day in the world, a moment of knowledge", "what the question says"},
}

// askOptions puts each group of options next to what holds without it.
func askOptions() *canvas {
	c := draw.New(960, 480, "A question alone is enough, and every option can be added to it")
	c.Box(30, 30, 900, 50, draw.People, "“What do we know about Globex?”")
	c.Text(30, 118, draw.Heading, "You can choose")
	c.Text(650, 118, draw.Heading, "If you do not")
	for i, s := range askChoices {
		y := 134 + float64(i)*66
		a := c.Box(30, y, 560, 56, draw.Agent, s[0], s[1])
		b := c.Box(650, y, 280, 56, draw.Quiet, "", s[2])
		c.Across("", a.Right(0), b.X)
	}
	return c
}

// askOptionsPhone is askOptions for a phone.
func askOptionsPhone(p *phone) {
	p.Box(draw.People, "“What do we know about Globex?”")
	for _, s := range askChoices {
		p.Card(draw.Agent, s[0], [2]string{"You can choose", s[1]}, [2]string{"If you do not", s[2]})
	}
}

// The drawings of docs/pages/automations.html: from a change to an action, what a rule says, why no change is missed,
// where the borders are, and how a run can stand.

// ruleActs are the kinds of action.
var ruleActs = [][2]string{
	{"Write", "a log line, a Slack message, a web hook"},
	{"Ask a model", "one question about the change"},
	{"Send an agent", "it searches graph and documents"},
	{"Call a tool", "of a connected MCP server"},
}

// rulesPath follows one change to the message it causes.
func rulesPath() *canvas {
	c := draw.New(960, 310, "From a change in the graph to an action")
	change := c.Box(30, 30, 200, 96, draw.Store, "The graph changes", "Billing was owned by George. Now it is Maria.")
	match := c.Box(273, 30, 200, 96, draw.Agent, "Which rules fit?", "Looked up in memory while the change is saved.")
	run := c.Box(516, 30, 200, 96, draw.Agent, "The rule runs", "Step by step, with waits in between.")
	look := c.Box(759, 30, 171, 96, draw.Agent, "Still true?", "Asked again after every wait.")
	c.Across("", change.Right(0), match.X)
	c.Across("", match.Right(0), run.X)
	c.Across("", run.Right(0), look.X)
	for i, t := range ruleActs {
		c.Box(30+float64(i)*229, 196, 213, 84, draw.Plain, t[0], t[1])
	}
	c.Down("then it acts", pt{X: 844, Y: 126}, 196)
	return c
}

// deaths are the three points where a process can die, and what happens then.
var deaths = [][2]string{
	{"Dies before the end?", "Neither was saved. Nothing to do."},
	{"Dies after the save?", "The match waits and is taken at the next start."},
	{"Dies in a step?", "Repeat it if that is safe. If not, ask a person."},
}

// rulesSafe shows what is written before each point where a process can die.
func rulesSafe() *canvas {
	c := draw.New(960, 330, "Why no change is missed, also when a process dies")
	save := c.Area(30, 30, 270, 150, "One transaction")
	c.Box(46, 72, 238, 42, draw.Store, "The new fact")
	c.Box(46, 124, 238, 42, draw.Store, "Rule 7 has to start")
	run := c.Box(375, 72, 230, 94, draw.Store, "A run and its job", "Named after the match, so it is never made twice.")
	step := c.Box(680, 72, 250, 94, draw.Store, "Each step, written down", "Done steps are not done again.")
	c.Across("", pt{X: save.X + save.W, Y: 119}, run.X)
	c.Across("", run.Right(0), step.X)
	for i, t := range []struct{ x, w float64 }{{30, 270}, {375, 230}, {680, 250}} {
		c.Box(t.x, 222, t.w, 82, draw.Quiet, deaths[i][0], deaths[i][1])
		c.Rule(pt{X: t.x + t.w/2, Y: []float64{180, 166, 166}[i]}, pt{X: t.x + t.w/2, Y: 222})
	}
	return c
}

// rulesBorders shows the two interfaces of the rules service.
func rulesBorders() *canvas {
	c := draw.New(960, 370, "The rules service touches the graph and the world through two small interfaces")
	graph := c.Box(30, 126, 200, 118, draw.Store, "The graph", "facts, things and the words of the ontology")
	c.Area(330, 30, 300, 310, "The rules service")
	c.Box(350, 74, 260, 76, draw.Agent, "Rules", "versions, who changed what")
	c.Box(350, 162, 260, 76, draw.Agent, "Runs", "steps, waits, questions for you")
	c.Box(350, 250, 260, 76, draw.Store, "Connections", "addresses, and keys kept encrypted")
	acts := c.Area(730, 30, 200, 310, "Actions")
	for i, t := range []string{"log", "webhook", "slack-post", "ask-model", "investigate", "MCP tools"} {
		c.Box(746, 70+float64(i)*43, 168, 36, draw.Plain, t)
	}
	c.Across("Graph", pt{X: 330, Y: 185}, graph.X+graph.W)
	c.Across("Action", pt{X: 630, Y: 185}, acts.X)
	return c
}

// runEnds are the ways a run can stand after waiting.
var runEnds = []struct {
	tone       draw.Tone
	name, says string
}{
	{draw.Store, "Done", "Every step is through."},
	{draw.Quiet, "Not needed", "The change was taken back while the rule waited."},
	{draw.Quiet, "Failed", "A step was refused. Try again when it is repaired."},
	{draw.People, "Needs you", "Nobody knows whether a message went out. You say: it did, or send it again."},
}

// rulesStates shows how a run can stand and what a person can do about it.
func rulesStates() *canvas {
	c := draw.New(960, 330, "How a run can stand")
	wait := c.Box(30, 126, 190, 78, draw.Agent, "Waiting", "for a time, or for its turn")
	for i, e := range runEnds {
		y := 30 + float64(i)*70
		b := c.Box(330, y, 600, 58, e.tone, e.name, e.says)
		c.Arrow("", wait.Right(0), pt{X: 275, Y: 165}, pt{X: 275, Y: y + 29}, b.Left(0))
	}
	return c
}

// rulesPathPhone is rulesPath for a phone.
func rulesPathPhone(p *phone) {
	p.Box(draw.Store, "The graph changes", "Billing was owned by George. Now it is Maria.")
	p.Down("")
	p.Box(draw.Agent, "Which rules fit?", "Looked up in memory while the change is saved.")
	p.Down("")
	p.Box(draw.Agent, "The rule runs", "Step by step, with waits in between.")
	p.Down("")
	p.Box(draw.Agent, "Still true?", "Asked again after every wait.")
	p.Say(draw.Small, "then it acts")
	for _, a := range ruleActs {
		p.Box(draw.Plain, a[0], a[1])
	}
}

// rulesSafePhone is rulesSafe for a phone.
func rulesSafePhone(p *phone) {
	p.Area("One transaction", func() {
		p.Pair(draw.Store, []string{"The new fact"}, []string{"Rule 7 has to start"})
	})
	p.Box(draw.Quiet, deaths[0][0], deaths[0][1])
	p.Down("")
	p.Box(draw.Store, "A run and its job", "Named after the match, so it is never made twice.")
	p.Box(draw.Quiet, deaths[1][0], deaths[1][1])
	p.Down("")
	p.Box(draw.Store, "Each step, written down", "Done steps are not done again.")
	p.Box(draw.Quiet, deaths[2][0], deaths[2][1])
}

// rulesBordersPhone is rulesBorders for a phone.
func rulesBordersPhone(p *phone) {
	p.Area("The rules service", func() {
		p.Box(draw.Agent, "Rules", "versions, who changed what")
		p.Box(draw.Agent, "Runs", "steps, waits, questions for you")
		p.Box(draw.Store, "Connections", "addresses, and keys kept encrypted")
	})
	p.Down("through the interface Graph")
	p.Box(draw.Store, "The graph", "facts, things and the words of the ontology")
	p.Skip()
	p.Box(draw.Agent, "The rules service")
	p.Down("through the interface Action")
	p.Area("Actions", func() {
		p.Pair(draw.Plain, []string{"log"}, []string{"webhook"})
		p.Pair(draw.Plain, []string{"slack-post"}, []string{"ask-model"})
		p.Pair(draw.Plain, []string{"investigate"}, []string{"MCP tools"})
	})
}

// rulesStatesPhone is rulesStates for a phone.
func rulesStatesPhone(p *phone) {
	p.Box(draw.Agent, "Waiting", "for a time, or for its turn")
	p.Branch(func() {
		for _, e := range runEnds {
			p.Box(e.tone, e.name, e.says)
		}
	})
}

// The drawings of docs/pages/samples.html: the story in the sample and how a sample comes and goes.

// samplePlans is what NASA said over the years about Artemis III, by the month of each document.
var samplePlans = [][2]string{
	{"September 2020", "Lands on the Moon in 2024"},
	{"November 2021", "Lands no earlier than 2025"},
	{"January 2024", "Lands in September 2026"},
	{"December 2024", "Lands in mid-2027"},
	{"February 2026", "Stays in low Earth orbit, 2027"},
	{"June 2026", "Randy Bresnik commands it"},
}

// sampleStory sets the plans on a line of time, above and below in turn.
func sampleStory() *canvas {
	c := draw.New(960, 330, "What NASA said about Artemis III, year by year")
	const line = 165.0
	c.Rule(pt{X: 30, Y: line}, pt{X: 930, Y: line})
	for i, e := range samplePlans {
		x, y, from := 30+float64(i)*134, 36.0, 126.0
		if i%2 == 1 {
			y, from = 204, 204
		}
		c.Box(x, y, 230, 90, draw.Source, e[1], e[0])
		c.Rule(pt{X: x + 115, Y: from}, pt{X: x + 115, Y: line})
		c.Dot(pt{X: x + 115, Y: line}, draw.Source)
	}
	return c
}

// sampleStoryPhone is sampleStory for a phone. Time runs downwards.
func sampleStoryPhone(p *phone) {
	for i, e := range samplePlans {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.Source, e[1], e[0])
	}
}

// sampleLife follows a sample from the first start to its deletion.
func sampleLife() *canvas {
	c := draw.New(960, 330, "What happens to the sample")
	you := c.Box(30, 80, 150, 96, draw.People, "Something new", "Argus, or a workspace")
	c.Area(220, 30, 440, 176, "A namespace of its own")
	read := c.Box(240, 80, 180, 96, draw.Agent, "Read, day by day", "releases, photos and a spreadsheet, no model")
	kept := c.Box(460, 80, 180, 96, draw.Store, "Every feature", "has something to show")
	tour := c.Box(720, 80, 210, 96, draw.People, "The tour", "highlights, or every feature")
	c.Across("", you.Right(0), read.X)
	c.Across("", read.Right(0), kept.X)
	c.Across("", kept.Right(0), tour.X)
	c.Box(30, 244, 390, 60, draw.Plain, "Your own namespace", "starts empty and is never touched")
	gone := c.Box(720, 244, 210, 60, draw.Quiet, "Deleted", "and stays away")
	c.Dashed("one click", pt{X: 550, Y: 206}, pt{X: 550, Y: 274}, gone.Left(0))
	return c
}

// sampleLifePhone is sampleLife for a phone.
func sampleLifePhone(p *phone) {
	p.Box(draw.People, "Something new", "Argus, or a workspace")
	p.Down("")
	p.Area("A namespace of its own", func() {
		p.Box(draw.Agent, "Read, day by day", "releases, photos and a spreadsheet, no model")
		p.Down("")
		p.Box(draw.Store, "Every feature", "has something to show")
	})
	p.Down("")
	p.Box(draw.People, "The tour", "highlights, or every feature")
	p.Maybe("one click")
	p.Box(draw.Quiet, "Deleted", "and stays away")
	p.Skip()
	p.Box(draw.Plain, "Your own namespace", "starts empty and is never touched")
}

// sampleHolds is what is in the sample, by where it is from, and where it is seen.
var sampleHolds = [][3]string{
	{"28 releases", "NASA, 2020 to 2026", "Facts, Ask, Timeline, Alerts"},
	{"121 photo records", "images.nasa.gov", "Records, Clusters, Taxonomies"},
	{"40 facilities", "data.nasa.gov, a spreadsheet", "Entities, Facts"},
	{"A made-up team", "marked as part of the sample", "Review, Proposals, Discussions"},
	{"What it set up", "live documents, tests, rules", "Live documents, Quality, Automations"},
}

// sampleParts shows what the sample holds and which screens show it.
func sampleParts() *canvas {
	c := draw.New(960, 420, "What is in the sample and where you see it")
	for i, h := range sampleHolds {
		y, tone := 24+float64(i)*78, draw.Source
		if i > 2 {
			tone = draw.People
		}
		from := c.Box(30, y, 330, 60, tone, h[0], h[1])
		to := c.Box(520, y, 410, 60, draw.Store, h[2])
		c.Across("", from.Right(0), to.X)
	}
	return c
}

// samplePartsPhone is sampleParts for a phone.
func samplePartsPhone(p *phone) {
	for i, h := range sampleHolds {
		if i > 0 {
			p.Skip()
		}
		tone := draw.Source
		if i > 2 {
			tone = draw.People
		}
		p.Box(tone, h[0], h[1])
		p.Down("")
		p.Box(draw.Store, h[2])
	}
}

// The diagram about spreadsheets: what each part of a sheet becomes.

// sheetParts are the parts of a sheet, what they look like, and what Argus makes of them.
var sheetParts = []struct {
	part, looks, becomes, how string
}{
	{"The first row", "Customer, Plan, Seats", "The words for kinds and links",
		"Customer is a kind of thing. Plan and Seats say something about one."},
	{"The first column", "Globex", "What the row is about", "Each row is about one customer."},
	{"The other cells", "Summit, 320", "One fact each, with the row as its quote",
		"Globex subscribes to Summit. Globex has 320 seats."},
	{"A long note", "“Globex moved to Slack in March...”", "A text under the table",
		"It is read like any other text."},
}

// sheetToFacts pairs each part of a sheet with what it becomes.
func sheetToFacts() *canvas {
	c := draw.New(960, 430, "What the parts of a sheet become")
	c.Text(30, 34, draw.Small, "In the sheet")
	c.Text(490, 34, draw.Small, "In Argus")
	for i, s := range sheetParts {
		y := 50 + float64(i)*94
		c.Box(30, y, 360, 78, draw.Source, s.part, s.looks)
		c.Box(490, y, 440, 78, draw.Agent, s.becomes, s.how)
		c.Across("", pt{X: 390, Y: y + 39}, 490)
	}
	return c
}

// sheetToFactsPhone is sheetToFacts for a phone.
func sheetToFactsPhone(p *phone) {
	p.Say(draw.Small, "In the sheet, and below it in Argus")
	for i, s := range sheetParts {
		if i > 0 {
			p.Skip()
		}
		p.Box(draw.Source, s.part, s.looks)
		p.Down("")
		p.Box(draw.Agent, s.becomes, s.how)
	}
}

// The drawings about bringing order into many documents: the three ways to do it, and how well groups agree with those
// of people. They are in docs/pages/how-it-works.html, quality.html and clusters.html.

// sorts are the ways to sort documents: the name, what each answers, an example, and what the graph can get of it.
var sorts = [3][4]string{
	{"Clusters", "Which documents are alike right now?", "300 reports of one error",
		"a pattern or a topic that you pin"},
	{"Taxonomies", "What is each document about?", "Payments, and in it Refunds",
		"the subjects, when you switch it on"},
	{"Records", "What is in the fields of each JSON object?", "all alerts of host web-02",
		"the fields that name things or are facts"},
}

const sortsNote = "Clusters change with the settings and with new documents. Subjects stay, and one that you " +
	"touched changes only when you say so."

// sortingWays leads documents into each way, and each way to the graph.
func sortingWays() *canvas {
	c := draw.New(960, 420, "Three ways to bring order into many documents")
	docs := c.Box(30, 62, 150, 266, draw.Source, "Your documents", "calls, reports, tickets, entries, JSON")
	c.Text(230, 44, draw.Heading, "Sort them by")
	c.Text(540, 44, draw.Heading, "For example")
	c.Text(740, 44, draw.Heading, "The graph can get")
	for i, s := range sorts {
		y := 62 + float64(i)*92
		way := c.Box(230, y, 270, 82, draw.Agent, s[0], s[1])
		c.Across("", pt{X: docs.X + docs.W, Y: y + 41}, way.X)
		seen := c.Box(540, y, 160, 82, draw.Plain, "", s[2])
		c.Rule(way.Right(0), seen.Left(0))
		graph := c.Box(740, y, 190, 82, draw.Store, "", s[3])
		c.Across("", seen.Right(0), graph.X)
	}
	c.Box(30, 350, 900, 46, draw.Plain, "", sortsNote)
	return c
}

// sortingWaysPhone is sortingWays for a phone.
func sortingWaysPhone(p *phone) {
	p.Box(draw.Source, "Your documents", "calls, reports, tickets, entries, JSON")
	p.Down("")
	for _, s := range sorts {
		p.Card(draw.Agent, s[0], [2]string{"Sort them by", s[1]}, [2]string{"For example", s[2]},
			[2]string{"The graph can get", s[3]})
	}
	p.Box(draw.Plain, "", sortsNote)
}

// sorters are the ways to group texts that were scored, with the colour of each.
var sorters = [4]struct {
	name string
	tone draw.Tone
}{
	{"shared words", draw.Plain}, {"meaning, small model", draw.Source}, {"meaning, larger model", draw.Agent},
	{"labels by a language model", draw.Store},
}

// sorted are the scores of the sorters on public texts, as in the tables of docs/pages/clusters.html.
var sorted = [3]struct {
	name, what string
	scores     [4]float64
}{
	{"Newsgroup posts", "20 groups", [4]float64{0.18, 0.54, 0.64, 0.67}},
	{"Encyclopedia entries", "62 groups", [4]float64{0.35, 0.37, 0.44, 0.48}},
	{"Questions to a bank", "77 groups", [4]float64{0.33, 0.65, 0.83, 0.42}},
}

const sortedNote = "B-cubed F1, where 1.00 is the same groups as people made. 1,000 texts of each set, one run."

// sortingScores compares the groups with those of people.
func sortingScores() *canvas {
	c := draw.New(960, 430, "How well groups of texts agree with the groups that people made")
	x := 30.0
	for i, s := range sorters {
		c.Bar(x, 34, 14, 14, s.tone)
		c.Text(x+22, 46, draw.Body, s.name)
		x += [4]float64{150, 210, 215, 0}[i]
	}
	for i, r := range sorted {
		y := 78 + float64(i)*108
		c.Text(30, y+34, draw.Strong, r.name)
		c.Text(30, y+54, draw.Small, r.what)
		for j, v := range r.scores {
			c.Bar(230, y+float64(j)*22, v*640, 18, sorters[j].tone)
			c.Text(238+v*640, y+14+float64(j)*22, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Text(230, 412, draw.Small, sortedNote)
	return c
}

// sortingScoresPhone is sortingScores for a phone.
func sortingScoresPhone(p *phone) {
	r := p.Reserve(100)
	for i, s := range sorters {
		y := r.Y + 2 + float64(i)*24
		p.Bar(r.X+2, y, 14, 14, s.tone)
		p.Text(r.X+24, y+12, draw.Body, s.name)
	}
	for _, g := range sorted {
		r := p.Reserve(138)
		p.Text(r.X+2, r.Y+16, draw.Strong, g.name)
		p.Text(r.X+2, r.Y+36, draw.Small, g.what)
		for j, v := range g.scores {
			y := r.Y + 46 + float64(j)*22
			p.Bar(r.X+2, y, v*(r.W-44), 18, sorters[j].tone)
			p.Text(r.X+8+v*(r.W-44), y+14, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, sortedNote)
}

// The diagrams of the README and docs/pages/how-it-works.html. They follow one call from Globex, a made-up customer.

// overview follows one sentence of a call into facts, to the people who fix them, and out again.
func overview() *canvas {
	c := draw.New(960, 566, "How Argus works: a sentence from a call becomes facts that people can correct")
	c.Shape(30, 30, 900, 98, draw.Source, "call")
	c.Text(50, 58, draw.Small, "Dana from Globex, on a support call on 10 June")
	marks := c.Quote(50, 98, "“We [moved from Slack to Teams] in May, and we are [still on the Scale plan].”")
	agents := c.Box(30, 178, 900, 64, draw.Agent, "Agents read it",
		"They learn which kinds of things the text talks about, and write down each fact with the words it came from.")
	c.Box(30, 296, 280, 80, draw.Store, "Globex used Slack", "Until May 2026")
	c.Box(340, 296, 280, 80, draw.Store, "Globex uses Teams", "Since May 2026")
	c.Box(650, 296, 280, 80, draw.Store, "Globex is on the Scale plan", "Still true on 10 June 2026")
	for _, m := range marks {
		c.Down("", pt{X: m.X + m.W/2, Y: m.Y + m.H + 3}, agents.Y)
	}
	for _, x := range []float64{170, 480, 790} {
		c.Down("", pt{X: x, Y: 242}, 296)
	}
	c.Box(30, 452, 435, 84, draw.People, "People correct it, whenever they have time",
		"Their word is final. Agents never overwrite it, and they learn from it.")
	c.Box(495, 452, 435, 84, draw.Plain, "Everyone can use it, right away",
		"Ask questions, browse, get alerts, call the API, connect an agent, export.")
	c.Down("fix, merge, confirm", pt{X: 170, Y: 452}, 376)
	c.Down("facts with their quotes", pt{X: 790, Y: 376}, 452)
	return c
}

// ontologyAndFacts shows what the ontology is and what a fact is, one above the other.
func ontologyAndFacts() *canvas {
	c := draw.New(960, 430, "The ontology says which kinds of things exist, and facts fill it in")
	c.Area(30, 30, 900, 170, "The ontology: which kinds of things there are, and how they connect")
	tool := c.Box(60, 92, 200, 76, draw.Plain, "Tool", "a product a customer uses")
	account := c.Box(380, 92, 200, 76, draw.Plain, "Account", "a customer company")
	plan := c.Box(700, 92, 200, 76, draw.Plain, "Plan", "what they pay for")
	c.Across("uses", account.Left(0), tool.X+tool.W)
	c.Across("is on", account.Right(0), plan.X)
	c.Area(30, 235, 900, 170, "")
	c.Text(46, 386, draw.Strong, "The facts: actual things, each with its quote, its dates and its review status")
	teams := c.Box(60, 285, 200, 76, draw.Store, "Teams", "a Tool")
	globex := c.Box(380, 285, 200, 76, draw.Store, "Globex", "an Account")
	scale := c.Box(700, 285, 200, 76, draw.Store, "Scale", "a Plan")
	c.Across("since May", globex.Left(0), teams.X+teams.W)
	c.Across("today", globex.Right(0), scale.X)
	for _, b := range []draw.Rect{teams, globex, scale} {
		c.Dashed("", b.Top(0), pt{X: b.X + b.W/2, Y: 168})
	}
	return c
}

// stages are the four stages of reading a file, each with its steps.
var stages = []struct {
	name  string
	tone  draw.Tone
	steps [][2]string
}{
	{"1. Read", draw.Source, [][2]string{
		{"Open the file", "PDF, Office, HTML, calls"},
		{"Hide personal data", "phones, emails, card numbers"},
		{"Cut into passages", "keeping who said what"},
	}},
	{"2. Learn the ontology", draw.Agent, [][2]string{
		{"Read openly", "note every kind of thing"},
		{"Vote", "three readings, majority wins"},
		{"Organise", "synonyms, hierarchy, rules"},
	}},
	{"3. Write the facts", draw.Agent, [][2]string{
		{"Extract", "only what the ontology allows"},
		{"Check the quote", "it must be in the source"},
		{"Match and score", "known names, confidence"},
	}},
	{"4. Keep it tidy", draw.Agent, [][2]string{
		{"Join duplicates", "two names, one thing"},
		{"End old facts", "when a newer source disagrees"},
		{"Summarise", "one paragraph per entity"},
	}},
}

// pipeline is every step from a file to a stored fact, in four stages.
func pipeline() *canvas {
	c := draw.New(960, 560, "The four stages: read, learn the ontology, write the facts, keep it tidy")
	for i, s := range stages {
		x := 30 + float64(i)*228
		c.Area(x, 30, 216, 336, s.name)
		for j, step := range s.steps {
			y := 70 + float64(j)*100
			b := c.Box(x+12, y, 192, 78, s.tone, step[0], step[1])
			if j > 0 {
				c.Down("", pt{X: b.X + 96, Y: y - 22}, y)
			}
		}
	}
	store := c.Box(30, 446, 900, 84, draw.Store, "Postgres keeps everything, and every earlier version of it",
		"Results are live as soon as a stage ends. A person's correction is locked: later runs work around it.")
	for i, label := range []string{"passages", "the ontology", "facts", "corrections"} {
		c.Down(label, pt{X: 100 + float64(i)*228, Y: 366}, store.Y)
	}
	return c
}

// readings are three readings of the same text, with what each of them found.
var readings = []struct {
	name  string
	found [3]string
}{
	{"First reading", [3]string{"works at", "Outage", "has type"}},
	{"Second reading", [3]string{"works for", "Outage", ""}},
	{"Third reading", [3]string{"works at", "", ""}},
}

// threeReadings shows why discovery reads everything three times.
func threeReadings() *canvas {
	c := draw.New(960, 380, "Three readings of the same documents, and a majority vote")
	for i, r := range readings {
		y := 30 + float64(i)*70
		c.Box(30, y, 180, 54, draw.Agent, r.name)
		for j, f := range r.found {
			x := 250 + float64(j)*232
			if f == "" {
				c.Box(x, y, 212, 54, draw.Quiet, "", "not found")
				continue
			}
			c.Box(x, y, 212, 54, draw.Plain, f)
		}
	}
	c.Box(30, 280, 180, 70, draw.Agent, "The vote")
	c.Box(250, 280, 212, 70, draw.Store, "Kept: works at", "one link, two wordings")
	c.Box(482, 280, 212, 70, draw.Store, "Kept: Outage", "two of three saw it")
	c.Box(714, 280, 212, 70, draw.Quiet, "Dropped", "only one reading saw it")
	for _, x := range []float64{120, 356, 588, 820} {
		c.Down("", pt{X: x, Y: 226}, 278)
	}
	return c
}

// evidence is what speaks for or against joining two names.
var evidence = [][2]string{
	{"Key", "the same account number"},
	{"Name", "a suffix, an acronym, a spelling"},
	{"Facts", "both use Teams and know Dana"},
	{"Against", "two different owners"},
}

// sameThing shows the evidence for joining two entities.
func sameThing() *canvas {
	c := draw.New(960, 330, "How Argus decides that two names are the same thing")
	a := c.Box(30, 60, 200, 70, draw.Store, "Globex Ltd", "from a call in February")
	b := c.Box(30, 200, 200, 70, draw.Store, "Globex", "from a wiki page")
	e := c.Area(300, 30, 330, 270, "The evidence")
	for i, t := range evidence {
		c.Box(316, 68+float64(i)*56, 298, 50, draw.Agent, t[0])
		c.Text(398, 98+float64(i)*56, draw.Body, t[1])
	}
	c.Arrow("", a.Right(0), pt{X: 265, Y: 95}, pt{X: 265, Y: 165}, e.Left(0))
	c.Arrow("", b.Right(0), pt{X: 265, Y: 235}, pt{X: 265, Y: 165}, e.Left(0))
	c.Box(710, 28, 220, 80, draw.Store, "Join them", "strong evidence, can be undone")
	c.Box(710, 125, 220, 80, draw.People, "Ask a person", "good evidence, or some against")
	c.Box(710, 222, 220, 80, draw.Quiet, "Leave them apart", "weak evidence")
	for _, y := range []float64{68, 165, 262} {
		c.Across("", pt{X: 630, Y: y}, 710)
	}
	return c
}

// overviewPhone is overview for a phone.
func overviewPhone(p *phone) {
	p.Quote(draw.Source, "Dana from Globex, on a support call on 10 June",
		"“We [moved from Slack to Teams] in May, and we are [still on the Scale plan].”", "")
	p.Down("")
	p.Box(draw.Agent, "Agents read it",
		"They learn which kinds of things the text talks about, and write down each fact with the words it came from.")
	p.Branch(func() {
		p.Box(draw.Store, "Globex used Slack", "Until May 2026")
		p.Box(draw.Store, "Globex uses Teams", "Since May 2026")
		p.Box(draw.Store, "Globex is on the Scale plan", "Still true on 10 June 2026")
	})
	p.Down("facts with their quotes")
	p.Box(draw.Plain, "Everyone can use it, right away",
		"Ask questions, browse, get alerts, call the API, connect an agent, export.")
	p.Box(draw.People, "People correct it, whenever they have time",
		"They fix, merge and confirm. Their word is final. Agents never overwrite it, and they learn from it.")
}

// ontologyAndFactsPhone is ontologyAndFacts for a phone.
func ontologyAndFactsPhone(p *phone) {
	p.Area("The ontology: which kinds of things there are, and how they connect", func() {
		p.Box(draw.Plain, "Account", "a customer company")
		p.Down("uses")
		p.Box(draw.Plain, "Tool", "a product a customer uses")
		p.Skip()
		p.Box(draw.Plain, "Account")
		p.Down("is on")
		p.Box(draw.Plain, "Plan", "what they pay for")
	})
	p.Maybe("filled in by")
	p.Area("The facts: actual things, each with its quote, its dates and its review status", func() {
		p.Box(draw.Store, "Globex", "an Account")
		p.Down("since May")
		p.Box(draw.Store, "Teams", "a Tool")
		p.Skip()
		p.Box(draw.Store, "Globex")
		p.Down("today")
		p.Box(draw.Store, "Scale", "a Plan")
	})
}

// pipelinePhone is pipeline for a phone.
func pipelinePhone(p *phone) {
	for i, s := range stages {
		if i > 0 {
			p.Down("")
		}
		p.Area(s.name, func() {
			for _, step := range s.steps {
				p.Box(s.tone, step[0], step[1])
			}
		})
	}
	p.Down("every stage saves its result")
	p.Box(draw.Store, "Postgres keeps everything, and every earlier version of it",
		"Results are live as soon as a stage ends. A person's correction is locked: later runs work around it.")
}

// threeReadingsPhone is threeReadings for a phone.
func threeReadingsPhone(p *phone) {
	for _, r := range readings {
		p.Area(r.name, func() {
			var found [][]string
			for _, f := range r.found {
				if f != "" {
					found = append(found, []string{f})
				}
			}
			p.Pair(draw.Plain, found...)
		})
	}
	p.Down("the vote")
	p.Box(draw.Store, "Kept: works at", "one link, two wordings")
	p.Box(draw.Store, "Kept: Outage", "two of three saw it")
	p.Box(draw.Quiet, "Dropped: has type", "only one reading saw it, two had not found it")
}

// sameThingPhone is sameThing for a phone.
func sameThingPhone(p *phone) {
	p.Box(draw.Store, "Globex Ltd", "from a call in February")
	p.Box(draw.Store, "Globex", "from a wiki page")
	p.Down("the same?")
	p.Area("The evidence", func() {
		for _, e := range evidence {
			p.Card(draw.Agent, "", e)
		}
	})
	p.Branch(func() {
		p.Box(draw.Store, "Join them", "strong evidence, can be undone")
		p.Box(draw.People, "Ask a person", "good evidence, or some against")
		p.Box(draw.Quiet, "Leave them apart", "weak evidence")
	})
}

// The diagrams of docs/pages/streams.html: the way of a message, and what comes again after a crash.

// streamPath follows a message from the program that writes it to the facts.
func streamPath() *canvas {
	c := draw.New(960, 400, "A message is stored in the background, and only then is the queue told that it is done")
	yours := c.Box(30, 60, 170, 90, draw.Source, "Your programs", "write messages and wait for nothing")
	topic := c.Box(250, 60, 170, 90, draw.Source, "Topic in Kafka", "keeps what Argus has not taken yet")
	c.Across("", yours.Right(0), topic.X)
	c.Area(470, 20, 460, 340, "Argus")
	take := c.Box(490, 60, 190, 90, draw.Agent, "1. Take", "up to 500 messages, each becomes an entry")
	store := c.Box(720, 60, 190, 90, draw.Store, "2. Store", "documents, which search finds at once")
	done := c.Box(490, 210, 190, 90, draw.Agent, "3. Done", "the group moves on in the topic")
	read := c.Box(720, 210, 190, 90, draw.Agent, "Later: read", "a job reads the facts, if you want them")
	c.Across("", topic.Right(0), take.X)
	c.Across("", take.Right(0), store.X)
	c.Arrow("", pt{X: 760, Y: 150}, pt{X: 760, Y: 180}, pt{X: 585, Y: 180}, pt{X: 585, Y: done.Y})
	c.Down("", pt{X: 860, Y: 150}, read.Y)
	c.Arrow("", done.Left(0), pt{X: 335, Y: 255}, pt{X: 335, Y: 150})
	c.Text(490, 340, draw.Small, "Too many wait to be read? Then Argus takes no more for now.")
	return c
}

// streamPathPhone is streamPath for a phone.
func streamPathPhone(p *phone) {
	p.Narrow()
	p.Box(draw.Source, "Your programs", "write messages and wait for nothing")
	p.Down("")
	topic := p.Box(draw.Source, "Topic in Kafka", "keeps what Argus has not taken yet")
	p.Down("")
	p.Area("Argus", func() {
		p.Box(draw.Agent, "1. Take", "up to 500 messages, each becomes an entry")
		p.Down("")
		p.Box(draw.Store, "2. Store", "documents, which search finds at once")
		p.Down("")
		p.Box(draw.Agent, "3. Done", "the group moves on in the topic")
	})
	p.Back(topic)
	p.Down("")
	p.Box(draw.Agent, "Later: read", "a job reads the facts, if you want them")
	p.Say(draw.Small, "Too many wait to be read? Then Argus takes no more for now.")
}

// streamCrash shows two batches, the second of which is stored but not done when the process dies.
func streamCrash() *canvas {
	c := draw.New(960, 300, "After a crash the last batch comes again, and what was stored stays as it is")
	c.Text(30, 50, draw.Strong, "In the topic")
	for i, m := range []string{"1", "2", "3", "4", "5", "6"} {
		c.Box(200+float64(i)*122, 24, 112, 44, draw.Source, "Message "+m)
	}
	c.Text(30, 130, draw.Strong, "Before the crash")
	c.Box(200, 100, 234, 60, draw.Store, "Stored and done")
	c.Box(444, 100, 234, 60, draw.Quiet, "Stored, not done yet")
	c.Text(700, 135, draw.Small, "the process dies here")
	c.Text(30, 220, draw.Strong, "After it")
	c.Box(444, 190, 234, 60, draw.Agent, "Come again", "found, nothing changes")
	c.Box(688, 190, 234, 60, draw.Agent, "Come for the first time", "stored")
	c.Text(200, 284, draw.Small, "An entry is known by its id, so it is never stored as two.")
	return c
}

// streamCrashPhone is streamCrash for a phone.
func streamCrashPhone(p *phone) {
	p.Area("In the topic", func() {
		p.Pair(draw.Source, []string{"Message 1"}, []string{"Message 2"})
		p.Pair(draw.Source, []string{"Message 3"}, []string{"Message 4"})
		p.Pair(draw.Source, []string{"Message 5"}, []string{"Message 6"})
	})
	p.Down("")
	p.Area("Before the crash", func() {
		p.Box(draw.Store, "Stored and done", "1 and 2")
		p.Box(draw.Quiet, "Stored, not done yet", "3 and 4")
		p.Say(draw.Small, "the process dies here")
	})
	p.Down("")
	p.Area("After it", func() {
		p.Box(draw.Agent, "Come again", "3 and 4", "found, nothing changes")
		p.Box(draw.Agent, "Come for the first time", "5 and 6", "stored")
	})
	p.Say(draw.Small, "An entry is known by its id, so it is never stored as two.")
}

// The drawings of docs/pages/taxonomies.html: a tree with its documents, how it is made and kept, how a document finds
// its place, who decides about a change, what an
// algorithm of your own decides, and how a model drafts from the top down.

const (
	treeMany   = "A document can be under up to three subjects. One that fits nowhere stays in Fits nowhere yet."
	treeModel  = "No step needs a language model. Each can use one when you switch it on."
	placePeers = "At every level only the subjects beside each other are compared."
	upkeepUndo = "Every change is in the history, and can be undone."
)

// treeLetters are documents of the example, each under a subject.
var treeLetters = []struct{ quote, subject string }{
	{"“My invoice has the wrong amount”", "Invoices"},
	{"“When does the refund reach my bank?”", "Refunds"},
	{"“The parcel never arrived”", "Delivery"},
}

// taxonomyTree is a small tree with a document under each narrow subject.
func taxonomyTree() *canvas {
	c := draw.New(960, 386, "A taxonomy goes from broad to narrow, and documents are filed under its subjects")
	c.Text(30, 44, draw.Heading, "Broad")
	c.Text(300, 44, draw.Heading, "Narrow")
	c.Text(600, 44, draw.Heading, "Documents")
	pay := c.Box(30, 108, 190, 60, draw.Store, "Payments")
	var at []draw.Rect
	for i, l := range treeLetters {
		y := 62 + float64(i)*90
		x := 300.0
		if i == 2 {
			x = 30
		}
		b := c.Box(x, y, 190, 60, draw.Store, l.subject)
		d := c.Box(600, y, 330, 60, draw.Source, l.quote)
		c.Rule(b.Right(0), d.Left(0))
		at = append(at, b)
	}
	c.Rule(pay.Right(-10), at[0].Left(0))
	c.Rule(pay.Right(10), at[1].Left(0))
	c.Box(30, 326, 900, 42, draw.Plain, treeMany)
	return c
}

// taxonomyTreePhone is taxonomyTree for a phone.
func taxonomyTreePhone(p *phone) {
	p.Say(draw.Small, "Broad subjects hold narrow ones, and documents are filed under them.")
	p.Area("Payments", func() {
		for _, l := range treeLetters[:2] {
			p.Box(draw.Store, l.subject)
			p.Down("")
			p.Box(draw.Source, l.quote)
			p.Skip()
		}
	})
	p.Skip()
	p.Box(draw.Store, treeLetters[2].subject)
	p.Down("")
	p.Box(draw.Source, treeLetters[2].quote)
	p.Box(draw.Plain, treeMany)
}

// treeSteps are the four steps of the work: what each is called, what it does, and what a model adds.
var treeSteps = [4][3]string{
	{"Draft", "Groups documents that use the same words, then groups again inside each group",
		"arranges the groups to fit the purpose"},
	{"Name", "Takes the words that tell a subject from its neighbours", "writes names and definitions"},
	{"File", "Puts each new document where its words fit", "reads what the words could not place"},
	{"Keep", "Looks for subjects that are too full, too alike or missing", "judges each finding and says why"},
}

// taxonomyWork shows the four steps, with and without a model.
func taxonomyWork() *canvas {
	c := draw.New(960, 356, "The four steps of the work on a taxonomy")
	for i, s := range treeSteps {
		x := 30 + float64(i)*232
		b := c.Box(x, 30, 204, 132, draw.Agent, s[0], s[1])
		m := c.Box(x, 196, 204, 84, draw.Plain, "With a model", s[2])
		c.Rule(b.Bottom(0), m.Top(0))
		if i < 3 {
			c.Across("", b.Right(0), x+232)
		}
	}
	c.Box(30, 300, 900, 40, draw.Plain, treeModel)
	return c
}

// taxonomyWorkPhone is taxonomyWork for a phone.
func taxonomyWorkPhone(p *phone) {
	for i, s := range treeSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(draw.Agent, s[0], s[1], "With a model: "+s[2])
	}
	p.Box(draw.Plain, treeModel)
}

// taxonomyPlace follows one document down the tree.
func taxonomyPlace() *canvas {
	c := draw.New(960, 350, "A document goes down the tree, one level at a time")
	doc := c.Box(30, 112, 230, 100, draw.Source, "A new letter", "“When does the refund reach my bank?”")
	c.Text(330, 44, draw.Heading, "First level")
	c.Text(670, 44, draw.Heading, "Second level")
	pay := c.Box(330, 62, 220, 64, draw.Store, "Payments", "fits best")
	c.Box(330, 138, 220, 50, draw.Plain, "Sign-in")
	c.Box(330, 200, 220, 50, draw.Plain, "Delivery")
	c.Arrow("", doc.Right(0), pt{X: 295, Y: 162}, pt{X: 295, Y: 94}, pay.Left(0))
	ref := c.Box(670, 62, 260, 64, draw.Store, "Refunds", "fits best, filed here")
	c.Box(670, 138, 260, 50, draw.Plain, "Invoices")
	c.Across("", pay.Right(0), ref.X)
	c.Box(30, 284, 900, 42, draw.Plain, placePeers)
	return c
}

// taxonomyPlacePhone is taxonomyPlace for a phone.
func taxonomyPlacePhone(p *phone) {
	p.Box(draw.Source, "A new letter", "“When does the refund reach my bank?”")
	p.Down("")
	p.Area("First level", func() {
		p.Box(draw.Store, "Payments", "fits best")
		p.Pair(draw.Plain, []string{"Sign-in"}, []string{"Delivery"})
	})
	p.Down("")
	p.Area("Second level", func() {
		p.Box(draw.Store, "Refunds", "fits best, filed here")
		p.Box(draw.Plain, "Invoices")
	})
	p.Box(draw.Plain, placePeers)
}

// taxonomyUpkeep shows who decides about a change that argus finds.
func taxonomyUpkeep() *canvas {
	c := draw.New(960, 330, "Who decides about a change that Argus finds")
	found := c.Box(30, 90, 220, 90, draw.Agent, "Argus finds a change", "18 letters about gift cards fit nowhere")
	ask := c.Box(330, 90, 230, 90, draw.Agent, "Has a person touched these subjects?")
	c.Across("", found.Right(0), ask.X)
	made := c.Box(700, 30, 230, 74, draw.Store, "Argus makes it", "and says so")
	wait := c.Box(700, 166, 230, 74, draw.People, "It waits for you", "accept it or turn it down")
	c.Arrow("no", ask.Right(-23), pt{X: 630, Y: 112}, pt{X: 630, Y: 67}, made.Left(0))
	c.Arrow("yes", ask.Right(23), pt{X: 630, Y: 158}, pt{X: 630, Y: 203}, wait.Left(0))
	c.Box(30, 270, 900, 42, draw.Plain, upkeepUndo)
	return c
}

// taxonomyUpkeepPhone is taxonomyUpkeep for a phone.
func taxonomyUpkeepPhone(p *phone) {
	p.Box(draw.Agent, "Argus finds a change", "18 letters about gift cards fit nowhere")
	p.Down("")
	p.Box(draw.Agent, "Has a person touched these subjects?")
	p.Branch(func() {
		p.Down("no")
		p.Box(draw.Store, "Argus makes it", "and says so")
		p.Down("yes")
		p.Box(draw.People, "It waits for you", "accept it or turn it down")
	})
	p.Box(draw.Plain, upkeepUndo)
}

// swapSteps are the four steps as an algorithm sees them: what it answers with, and what Argus does with that.
var swapSteps = [4][4]string{
	{"Builder", "a tree of subjects", "Shared code", "checks it and keeps it"},
	{"Namer", "names", "Shared code", "keeps the names people gave"},
	{"Filer", "places for each document", "Shared code", "puts what people decided first, finds the quotes"},
	{"Keeper", "changes that would help", "Shared code", "makes or suggests each, with undo"},
}

// swapAgain says when documents are filed again.
const swapAgain = "Name another filer in the settings, and every document is filed again."

// taxonomySwap shows what an algorithm decides, and what stays when it is swapped.
func taxonomySwap() *canvas {
	c := draw.New(960, 350, "An algorithm only answers, and shared code does the rest")
	for i, s := range swapSteps {
		x := 30 + float64(i)*232
		a := c.Box(x, 30, 204, 84, draw.Source, s[0], s[1])
		b := c.Box(x, 160, 204, 108, draw.Agent, s[2], s[3])
		c.Down("", a.Bottom(0), b.Y)
	}
	c.Box(30, 292, 900, 40, draw.Plain, swapAgain)
	return c
}

// taxonomySwapPhone is taxonomySwap for a phone.
func taxonomySwapPhone(p *phone) {
	for _, s := range swapSteps {
		p.Box(draw.Source, s[0], s[1])
		p.Down("")
		p.Box(draw.Agent, s[2], s[3])
		p.Skip()
	}
	p.Box(draw.Plain, swapAgain)
}

// downSteps are the steps of a draft from the top down.
var downSteps = [3][2]string{
	{"Read a sample", "Each document gets a topic, in the words of the model"},
	{"Make one level", "Topics that belong together become a subject"},
	{"Look for the rest", "Many documents without a place get more subjects"},
}

const (
	downAgain = "The same again inside each subject with many documents, until the tree is as deep as you want"
	downOther = "The other documents are filed by words, without a model."
)

// taxonomyTopDown shows how a model drafts a tree from the top down.
func taxonomyTopDown() *canvas {
	c := draw.New(960, 330, "A draft from the top down, one level at a time")
	var at []draw.Rect
	for i, s := range downSteps {
		x := 30 + float64(i)*306
		at = append(at, c.Box(x, 30, 288, 96, draw.Agent, s[0], s[1]))
		if i > 0 {
			c.Across("", at[i-1].Right(0), x)
		}
	}
	again := c.Box(183, 184, 594, 60, draw.Agent, downAgain)
	c.Down("", at[2].Bottom(-100), again.Y)
	c.Arrow("", again.Left(0), pt{X: 120, Y: 214}, at[0].Bottom(-54))
	c.Box(30, 272, 900, 40, draw.Plain, downOther)
	return c
}

// taxonomyTopDownPhone is taxonomyTopDown for a phone.
func taxonomyTopDownPhone(p *phone) {
	for _, s := range downSteps {
		p.Box(draw.Agent, s[0], s[1])
		p.Down("")
	}
	p.Box(draw.Agent, downAgain)
	p.Box(draw.Plain, downOther)
}

// The diagrams of docs/pages/telemetry.html: where telemetry goes, what one trace holds, and the dashboards.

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

// spans are a file that somebody drops, and what becomes of it.
var spans = []span{
	{"POST /ui/uploads", "somebody drops a file, and may go on", 0, 0.08, draw.Plain},
	{"argus.job ingest.parse", "a worker reads the text of the file", 0.1, 0.32, draw.Agent},
	{"INSERT ingest", "each statement, with $1 for a value", 0.16, 0.28, draw.Store},
	{"argus.job extraction.learn", "the next job finds the facts in it", 0.34, 1, draw.Agent},
	{"chat", "the model call: which model, tokens, cost", 0.4, 0.86, draw.Source},
}

// oneTrace shows the spans of an upload over time.
func oneTrace() *canvas {
	c := draw.New(960, 330, "One upload as a trace: the request, and the work in the background that it set off")
	for i, s := range spans {
		y := 30 + float64(i)*52
		c.Text(30, y+16, draw.Strong, s.name)
		c.Text(30, y+36, draw.Small, s.text)
		c.Bar(350+580*s.from, y+4, 580*(s.to-s.from), 30, s.tone)
	}
	c.Text(350, 312, draw.Small, "start")
	c.Text(850, 312, draw.Small, "facts are there")
	return c
}

// oneTracePhone is oneTrace for a phone.
func oneTracePhone(p *phone) {
	p.Say(draw.Small, "From the start until the facts are there. What a step calls is inside it.")
	p.Box(spans[0].tone, spans[0].name, spans[0].text)
	for i := 1; i < len(spans); i += 2 {
		p.Down("")
		p.Area(spans[i].name, func() {
			p.Say(draw.Small, spans[i].text)
			p.Box(spans[i+1].tone, spans[i+1].name, spans[i+1].text)
		})
	}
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

// The diagrams of docs/pages/answer-tests.html: one run of a dataset, and who sees what of it.

// answerTests follows a dataset through a run to its verdicts.
func answerTests() *canvas {
	c := draw.New(960, 390, "One run of a dataset")
	set := c.Box(30, 56, 220, 90, draw.People, "Dataset", "questions, with what a right answer looks like")
	ask := c.Box(340, 56, 260, 90, draw.Agent, "Ask each question", "in the chosen namespace, the way a user would")
	free := c.Box(690, 56, 240, 90, draw.Agent, "Free checks", "cited facts, rows of a query, “should not know”")
	c.Across("", set.Right(0), ask.X)
	c.Across("", ask.Right(0), free.X)
	model := c.Box(690, 200, 240, 80, draw.Agent, "A model grades", "only what is written in words")
	c.Down("", pt{X: 810, Y: 146}, model.Y)
	verdict := c.Box(340, 200, 260, 80, draw.Store, "Verdict", "right, partly right, wrong, not graded")
	c.Across("", pt{X: model.X, Y: 240}, 600)
	c.Box(30, 200, 220, 80, draw.People, "You disagree?", "Your verdict counts instead.")
	c.Across("", pt{X: 250, Y: 240}, verdict.X)
	c.Box(340, 316, 590, 50, draw.Store, "Compare with an earlier run: what got worse?")
	c.Down("", pt{X: 470, Y: 280}, 316)
	return c
}

// sights are the things of a dataset and what Sam sees of them.
var sights = []struct {
	title, sub, sam string
}{
	{"The dataset and its questions", "They belong to the tenant.", "yes"},
	{"A question marked as about legal", "What is expected may give something away.", "“1 hidden”"},
	{"A run on sales, with its answers", "The answers come from sales.", "yes"},
	{"A run on legal, with its answers", "The answers come from legal.", "nothing"},
}

// answerTestsSight shows what of a tenant's dataset two people see.
func answerTestsSight() *canvas {
	c := draw.New(960, 380, "Dana may ask in sales and in legal, Sam only in sales")
	c.Text(30, 62, draw.Small, "Dana may ask in sales and in legal. Sam may only ask in sales.")
	c.Text(640, 62, draw.Strong, "Dana sees")
	c.Text(800, 62, draw.Strong, "Sam sees")
	for i, r := range sights {
		y := 80 + float64(i)*72
		c.Box(30, y, 570, 60, draw.Store, r.title, r.sub)
		c.Box(640, y, 130, 60, draw.People, "yes")
		style := draw.People
		if r.sam != "yes" {
			style = draw.Quiet
		}
		c.Box(800, y, 130, 60, style, r.sam)
	}
	return c
}

// answerTestsPhone is answerTests for a phone.
func answerTestsPhone(p *phone) {
	p.Box(draw.People, "Dataset", "questions, with what a right answer looks like")
	p.Down("")
	p.Box(draw.Agent, "Ask each question", "in the chosen namespace, the way a user would")
	p.Down("")
	p.Box(draw.Agent, "Free checks", "cited facts, rows of a query, “should not know”")
	p.Down("")
	p.Box(draw.Agent, "A model grades", "only what is written in words")
	p.Down("")
	p.Box(draw.Store, "Verdict", "right, partly right, wrong, not graded")
	p.Down("")
	p.Box(draw.Store, "Compare with an earlier run: what got worse?")
	p.Skip()
	p.Box(draw.People, "You disagree?", "Your verdict counts instead.")
}

// answerTestsSightPhone is answerTestsSight for a phone.
func answerTestsSightPhone(p *phone) {
	p.Say(draw.Body, "Dana may ask in sales and in legal. Sam may only ask in sales.")
	for _, r := range sights {
		p.Box(draw.Store, r.title, r.sub)
		p.Card(draw.Plain, "", [2]string{"Dana sees", "yes"}, [2]string{"Sam sees", r.sam})
	}
}

// The diagrams of docs/pages/time.html: when something was true, and when we knew it.

// months are the columns of the time axis.
var months = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul"}

// twoTimes draws which chat tool Globex used, on both time axes.
func twoTimes() *canvas {
	c := draw.New(960, 440, "What we believed about Globex's chat tool, before and after the call of 10 June")
	const left, month = 230, 98.0
	c.Text(left, 48, draw.Strong, "When it was true in the world")
	for i, m := range months {
		x := left + float64(i)*month
		c.Text(x+6, 78, draw.Small, m)
		c.Rule(pt{X: x, Y: 66}, pt{X: x, Y: 296})
	}
	c.Text(30, 122, draw.Strong, "What we knew in April")
	c.Text(30, 143, draw.Small, "after a call on 1 February")
	c.Box(left+month, 98, 6*month, 64, draw.Store, "Slack", "from 1 February, no end in sight")
	c.Text(30, 226, draw.Strong, "What we know today")
	c.Text(30, 247, draw.Small, "after the call on 10 June")
	c.Box(left+month, 202, 3*month-3, 64, draw.Store, "Slack", "1 February until 1 May")
	c.Box(left+4*month+3, 202, 3*month-3, 64, draw.Store, "Teams", "from 1 May")
	c.Box(30, 330, 435, 80, draw.Plain, "“Which tool did they use on 20 May?”",
		"Teams. This asks about the world, with what we know today.")
	c.Box(495, 330, 435, 80, draw.Plain, "“What did we believe on 20 May?”",
		"Slack. This asks about our knowledge, and nothing was overwritten.")
	return c
}

// changeOrCorrection sets the two reasons a fact gets a new version side by side.
func changeOrCorrection() *canvas {
	c := draw.New(960, 330, "A change in the world keeps both facts, a correction replaces one")
	c.Area(30, 30, 435, 270, "The world changed")
	c.Shape(50, 70, 395, 48, draw.Source, "change")
	c.Quote(64, 101, "“We moved to Scale on 1 March.”")
	c.Box(50, 164, 186, 64, draw.Store, "Starter", "until 1 March")
	c.Box(259, 164, 186, 64, draw.Store, "Scale", "from 1 March")
	c.Down("", pt{X: 143, Y: 118}, 164)
	c.Down("", pt{X: 352, Y: 118}, 164)
	c.Note(50, 260, 395, draw.Body, "Both are true, each in its own time. The history of the world has two entries.")
	c.Area(495, 30, 435, 270, "We were wrong")
	c.Shape(515, 70, 395, 48, draw.People, "correction")
	c.Quote(529, 101, "“It was never Starter, it was Scale.”")
	c.Box(515, 164, 186, 64, draw.Quiet, "Starter", "believed until today")
	c.Box(724, 164, 186, 64, draw.Store, "Scale", "all along")
	c.Down("", pt{X: 608, Y: 118}, 164)
	c.Down("", pt{X: 817, Y: 118}, 164)
	c.Note(515, 260, 395, draw.Body, "Only one is true. The old belief stays readable for questions about the past.")
	return c
}

// twoTimesPhone is twoTimes for a phone. Its months run over the same scale.
func twoTimesPhone(p *phone) {
	p.Say(draw.Strong, "When it was true in the world")
	r := p.Reserve(290)
	month := r.W / 7
	at := func(m int) float64 { return r.X + float64(m)*month }
	for i, m := range months {
		p.Text(at(i)+4, r.Y+14, draw.Small, m)
		p.Rule(pt{X: at(i), Y: r.Y}, pt{X: at(i), Y: r.Y + 26})
	}
	p.Rule(pt{X: r.X, Y: r.Y + 26}, pt{X: r.X + r.W, Y: r.Y + 26})
	p.Text(r.X, r.Y+58, draw.Strong, "What we knew in April")
	p.Text(r.X, r.Y+78, draw.Small, "after a call on 1 February")
	p.Canvas.Box(at(1), r.Y+92, 6*month, 62, draw.Store, "Slack", "from 1 February, no end in sight")
	p.Text(r.X, r.Y+190, draw.Strong, "What we know today")
	p.Text(r.X, r.Y+210, draw.Small, "after the call on 10 June")
	p.Canvas.Box(at(1), r.Y+224, 3*month-3, 62, draw.Store, "Slack", "until 1 May")
	p.Canvas.Box(at(4)+3, r.Y+224, 3*month-3, 62, draw.Store, "Teams", "from 1 May")
	p.Skip()
	p.Box(draw.Plain, "“Which tool did they use on 20 May?”",
		"Teams. This asks about the world, with what we know today.")
	p.Box(draw.Plain, "“What did we believe on 20 May?”",
		"Slack. This asks about our knowledge, and nothing was overwritten.")
}

// changeOrCorrectionPhone is changeOrCorrection for a phone.
func changeOrCorrectionPhone(p *phone) {
	p.Area("The world changed", func() {
		p.Quote(draw.Source, "", "“We moved to Scale on 1 March.”", "")
		p.Down("")
		p.Pair(draw.Store, []string{"Starter", "until 1 March"}, []string{"Scale", "from 1 March"})
		p.Say(draw.Body, "Both are true, each in its own time. The history of the world has two entries.")
	})
	p.Area("We were wrong", func() {
		p.Quote(draw.People, "", "“It was never Starter, it was Scale.”", "")
		p.Branch(func() {
			p.Box(draw.Quiet, "Starter", "believed until today")
			p.Box(draw.Store, "Scale", "all along")
		})
		p.Say(draw.Body, "Only one is true. The old belief stays readable for questions about the past.")
	})
}

// changelogEntries are the four entries of the example, oldest first: what happened, the day, the value and the reason.
var changelogEntries = []struct {
	tone              draw.Tone
	title, day, value string
	reason            string
}{
	{draw.Source, "First recorded", "1 February", "Starter", "a call says so"},
	{draw.Source, "Confirmed", "14 February", "Starter", "a second call says the same"},
	{draw.Source, "Changed", "10 March", "Starter to Scale", "a call: “we moved to Scale”"},
	{draw.People, "Corrected", "12 March", "Scale to Summit", "Dana read the contract"},
}

// changelog draws how the versions of three facts read as one list of changes.
func changelog() *canvas {
	c := draw.New(960, 330, "The plan of Globex, as a changelog")
	c.Rule(pt{X: 30, Y: 70}, pt{X: 930, Y: 70})
	for i, e := range changelogEntries {
		x := 30 + float64(i)*230
		c.Dot(pt{X: x + 105, Y: 70}, e.tone)
		c.Center(x+105, 48, draw.Small, e.day)
		c.Box(x, 92, 210, 100, e.tone, e.title, e.value, e.reason)
	}
	c.Box(30, 236, 440, 64, draw.Store, "Starter", "one fact, two sources")
	c.Box(490, 236, 210, 64, draw.Quiet, "Scale", "rejected, still readable")
	c.Box(720, 236, 210, 64, draw.Store, "Summit", "what holds now")
	for i := range changelogEntries {
		x := 135 + float64(i)*230
		c.Arrow("", pt{X: x, Y: 236}, pt{X: x, Y: 192})
	}
	return c
}

// changelogPhone is changelog for a phone.
func changelogPhone(p *phone) {
	for i, e := range changelogEntries {
		if i > 0 {
			p.Down("")
		}
		p.Box(e.tone, e.title, e.day, e.value, e.reason)
	}
	p.Skip()
	p.Say(draw.Strong, "Read from the versions of three facts")
	p.Box(draw.Store, "Starter", "one fact, two sources")
	p.Box(draw.Quiet, "Scale", "rejected, still readable")
	p.Box(draw.Store, "Summit", "what holds now")
}

// The drawings about upgrades: the way from one version to the next, what happens to the tables, what an older argus
// does on a database that a newer one changed, and how a change of the tables is spread over two releases.

// upgradeStages are what a person does, in order.
var upgradeStages = [][]string{
	{"1. Read the notes", "what changes, and", "is there a way back"},
	{"2. Check", "what would change,", "without changing it"},
	{"3. Back up", "the database holds", "everything"},
	{"4. Stop and start", "the new one brings", "the database along"},
	{"5. Look", "/readyz says 200", "and the new version"},
}

// upgradeWay shows the steps, and the way back.
func upgradeWay() *canvas {
	c := draw.New(960, 300, "Five steps from one version to the next, and the way back")
	var boxes []draw.Rect
	for i, s := range upgradeStages {
		tone := draw.Plain
		if i == 3 {
			tone = draw.Agent
		}
		boxes = append(boxes, c.Box(30+float64(i)*184, 40, 164, 96, tone, s[0], s[1:]...))
		if i > 0 {
			c.Across("", boxes[i-1].Right(0), boxes[i].X)
		}
	}
	back := c.Box(214, 210, 716, 60, draw.Quiet, "The way back",
		"Restore the backup and start the old version. After additions only, the old version just starts.")
	c.Dashed("", boxes[4].Bottom(0), pt{X: boxes[4].Bottom(0).X, Y: back.Y})
	return c
}

// upgradeWayPhone is upgradeWay for a phone.
func upgradeWayPhone(p *phone) {
	for i, s := range upgradeStages {
		tone := draw.Plain
		if i == 3 {
			tone = draw.Agent
		}
		p.Box(tone, s[0], s[1:]...)
		if i < len(upgradeStages)-1 {
			p.Down("")
		}
	}
	p.Maybe("")
	p.Box(draw.Quiet, "The way back",
		"Restore the backup and start the old version. After additions only, the old version just starts.")
}

// upgradeSteps follows a database through one upgrade.
func upgradeSteps() *canvas {
	c := draw.New(960, 400, "What the first start of a new argus does with the database")
	was := c.Box(30, 86, 150, 96, draw.Store, "Before", "the tables of the", "version before")
	c.Area(220, 30, 500, 212, "One transaction for the whole database")
	compare := c.Box(240, 86, 140, 96, draw.Plain, "1. Compare", "which files did", "not run here yet")
	run := c.Box(400, 86, 140, 96, draw.Plain, "2. Run them", "schema after", "schema, in order")
	note := c.Box(560, 86, 140, 96, draw.Plain, "3. Note them", "with the version", "that ran them")
	c.Center(470, 218, draw.Small, "Other processes that start meanwhile wait")
	now := c.Box(770, 86, 160, 96, draw.Store, "After", "the same data in", "the new tables")
	c.Across("", was.Right(0), compare.X)
	c.Across("", compare.Right(0), run.X)
	c.Across("", run.Right(0), note.X)
	c.Across("", note.Right(0), now.X)
	failed := c.Box(770, 290, 160, 80, draw.Quiet, "As before", "nothing was", "changed or lost")
	c.Dashed("any step fails", pt{X: 470, Y: 242}, pt{X: 470, Y: 330}, failed.Left(0))
	return c
}

// upgradeStepsPhone is upgradeSteps for a phone.
func upgradeStepsPhone(p *phone) {
	p.Box(draw.Store, "Before", "the tables of the version before")
	p.Down("")
	p.Area("One transaction for the whole database", func() {
		p.Box(draw.Plain, "1. Compare", "which files did not run here yet")
		p.Down("")
		p.Box(draw.Plain, "2. Run them", "schema by schema, in order")
		p.Down("")
		p.Box(draw.Plain, "3. Note them", "with the version that ran them")
		p.Say(draw.Small, "Other processes that start meanwhile wait")
	})
	p.Branch(func() {
		p.Box(draw.Store, "After", "the same data in the new tables")
		p.Box(draw.Quiet, "As before", "Any step fails: nothing was changed or lost")
	})
}

// olderArgus shows what an argus does on a database with files that it does not know.
func olderArgus() *canvas {
	c := draw.New(960, 330, "What an older argus does on a database that a newer one changed")
	old := c.Box(30, 116, 190, 96, draw.Agent, "An older argus", "starts, or opens", "a new connection")
	ask := c.Box(300, 116, 220, 96, draw.Plain, "Files it does not know?",
		"The notes in the database", "say what each one did")
	on := c.Box(690, 40, 240, 96, draw.Store, "It goes on", "They only added tables,", "indexes or columns")
	stop := c.Box(690, 194, 240, 96, draw.Quiet, "It stops", "and says which version", "to start instead")
	c.Across("", old.Right(0), ask.X)
	up, down := ask.Right(-24), ask.Right(24)
	c.Arrow("additions", up, pt{X: 650, Y: up.Y}, pt{X: 650, Y: on.Left(0).Y}, on.Left(0))
	c.Dashed("anything else", down, pt{X: 650, Y: down.Y}, pt{X: 650, Y: stop.Left(0).Y}, stop.Left(0))
	return c
}

// olderArgusPhone is olderArgus for a phone.
func olderArgusPhone(p *phone) {
	p.Box(draw.Agent, "An older argus", "starts, or opens a new connection")
	p.Down("")
	p.Box(draw.Plain, "Files it does not know?", "The notes in the database say what each one did")
	p.Branch(func() {
		p.Box(draw.Store, "It goes on", "They only added tables, indexes or columns")
		p.Box(draw.Quiet, "It stops", "They did anything else, and it says which version to start instead")
	})
}

// twoReleases shows how a column is replaced while there is a way back all the time.
func twoReleases() *canvas {
	c := draw.New(960, 330, "Replacing a column in two releases")
	names := [][]string{{"Version 1", "name"}, {"Version 2", "name", "label"}, {"Version 3", "label"}}
	says := []string{"reads and writes name", "writes both, reads label", "name is dropped"}
	var boxes []draw.Rect
	for i, n := range names {
		x := 30 + float64(i)*330
		boxes = append(boxes, c.Area(x, 30, 240, 180, n[0]))
		for j, col := range n[1:] {
			c.Box(x+20+float64(j)*102, 82, 98, 54, draw.Store, col)
		}
		c.Center(x+120, 180, draw.Small, says[i])
		if i > 0 {
			c.Across("", boxes[i-1].Right(0), boxes[i].X)
		}
	}
	c.Box(30, 240, 570, 60, draw.Agent, "An addition", "Version 1 still runs on this database.")
	c.Box(690, 240, 240, 60, draw.Quiet, "One way", "Version 1 is stopped.")
	return c
}

// twoReleasesPhone is twoReleases for a phone.
func twoReleasesPhone(p *phone) {
	p.Area("Version 1", func() {
		p.Box(draw.Store, "name")
		p.Say(draw.Small, "reads and writes name")
	})
	p.Down("")
	p.Area("Version 2", func() {
		p.Pair(draw.Store, []string{"name"}, []string{"label"})
		p.Say(draw.Small, "writes both, reads label")
	})
	p.Box(draw.Agent, "An addition", "Version 1 still runs on this database.")
	p.Down("")
	p.Area("Version 3", func() {
		p.Box(draw.Store, "label")
		p.Say(draw.Small, "name is dropped")
	})
	p.Box(draw.Quiet, "One way", "Version 1 is stopped.")
}

// keptThings are what a person has, and what an upgrade does with each.
var keptThings = [][]string{
	{"Postgres", "upgraded in place,", "all of it or nothing"},
	{"Search documents", "built again from Postgres", "when their form changed"},
	{"argus.yaml", "read before anything else,", "a gone setting is named"},
	{"Files", "stay as they are"},
}

// upgradeTouches shows what an upgrade does with everything that outlives a process.
func upgradeTouches() *canvas {
	c := draw.New(960, 280, "What an upgrade does with everything that you keep")
	top := c.Box(360, 24, 240, 60, draw.Agent, "The new argus", "starts for the first time")
	c.Rule(top.Bottom(0), pt{X: 480, Y: 118})
	c.Rule(pt{X: 135, Y: 118}, pt{X: 825, Y: 118})
	for i, k := range keptThings {
		tone := draw.Store
		if i == 2 {
			tone = draw.Source
		}
		b := c.Box(30+float64(i)*230, 160, 210, 92, tone, k[0], k[1:]...)
		c.Down("", pt{X: b.Top(0).X, Y: 118}, b.Y)
	}
	return c
}

// upgradeTouchesPhone is upgradeTouches for a phone.
func upgradeTouchesPhone(p *phone) {
	p.Box(draw.Agent, "The new argus", "starts for the first time")
	p.Branch(func() {
		for i, k := range keptThings {
			tone := draw.Store
			if i == 2 {
				tone = draw.Source
			}
			p.Box(tone, k[0], k[1:]...)
		}
	})
}

// The diagrams about using the graph: asking, reasoning, and adding files.

// askSteps are the five steps from a question to its facts.
var askSteps = [][2]string{
	{"1. Anchor", "Find Globex by name or alias"},
	{"2. Search", "Only if no name matched"},
	{"3. Expand", "Follow its links, as of March"},
	{"4. Rank", "Best match to the words first"},
	{"5. Read", "Exact rows and their quotes"},
}

// ask follows one question through the five steps of retrieval to a cited answer.
func ask() *canvas {
	c := draw.New(960, 470, "How a question becomes an answer with quotes")
	c.Shape(30, 30, 900, 62, draw.People, "question")
	marks := c.Quote(50, 69, "“Which [chat tool] did [Globex] use [in March]?”")
	c.Center(marks[0].X+marks[0].W/2, 122, draw.Small, "a kind of link")
	c.Center(marks[1].X+marks[1].W/2, 122, draw.Small, "a thing")
	c.Center(marks[2].X+marks[2].W/2+12, 122, draw.Small, "a time in the world")
	for i, s := range askSteps {
		x := 30 + float64(i)*184
		c.Box(x, 160, 164, 96, askTone(i), s[0], s[1])
		if i > 0 {
			c.Across("", pt{X: x - 20, Y: 208}, x)
		}
	}
	c.Text(30, 284, draw.Small, "Green steps read Postgres, which is always exact. Blue steps use the search index.")
	c.Box(30, 320, 435, 120, draw.Plain, "Globex used Slack in March 2026. [1]",
		"Every sentence of an answer points at a fact on record. If there is none, the answer says so.")
	c.Shape(495, 320, 435, 120, draw.Source, "receipt")
	c.Text(515, 350, draw.Small, "[1] Call with Globex, 1 February 2026")
	c.Quote(515, 388, "“[Our alerts all go to Slack.]”")
	c.Text(515, 420, draw.Small, "Click it to open the call at this sentence.")
	return c
}

// proof shows an answer of the reasoner with the reasons under it.
func proof() *canvas {
	c := draw.New(960, 400, "A proof: why a piston is part of a vehicle")
	top := c.Box(280, 30, 400, 76, draw.Agent, "Is a piston part of a vehicle? Yes.",
		"Every car is a vehicle, so parts of cars count.")
	mid := c.Box(110, 162, 400, 66, draw.Agent, "A piston is part of a car", "A part of a part is a part.")
	kind := c.Box(630, 294, 300, 76, draw.Store, "A car is a kind of vehicle", "from the ontology")
	c.Box(30, 294, 270, 76, draw.Store, "A piston is part of an engine", "stated by Ana")
	c.Box(320, 294, 270, 76, draw.Store, "An engine is part of a car", "stated by Ana")
	c.Down("", pt{X: 395, Y: 162}, top.Y+top.H)
	c.Arrow("", kind.Top(0), pt{X: 780, Y: 134}, pt{X: 565, Y: 134}, pt{X: 565, Y: 106})
	c.Down("", pt{X: 205, Y: 294}, mid.Y+mid.H)
	c.Down("", pt{X: 415, Y: 294}, mid.Y+mid.H)
	c.Text(30, 60, draw.Small, "Blue follows from")
	c.Text(30, 78, draw.Small, "what is below it.")
	return c
}

// fileSteps are the stages of a dropped file.
var fileSteps = []struct {
	name, text string
	tone       draw.Tone
}{
	{"Drop or paste", "PDF, Word, Excel, slides, calls, or plain text", draw.People},
	{"Store", "The bytes are safe and a job is waiting", draw.Store},
	{"Read", "Headings, tables and speakers are kept", draw.Source},
	{"Learn", "New kinds of things join the ontology", draw.Agent},
	{"Extract", "Facts appear, each with its quote", draw.Agent},
}

// files shows what happens to a file dropped on the workbench.
func files() *canvas {
	c := draw.New(960, 300, "What happens to a file or text added on the workbench")
	for i, s := range fileSteps {
		x := 30 + float64(i)*184
		c.Box(x, 40, 164, 110, s.tone, s.name, s.text)
		if i > 0 {
			c.Across("", pt{X: x - 20, Y: 95}, x)
		}
	}
	c.Box(30, 200, 435, 70, draw.Quiet, "Refused, with the reason", "A scan without text, a password, an old .doc file")
	c.Box(495, 200, 435, 70, draw.Quiet, "Recognised", "The same file adds nothing. A changed one is a new revision.")
	c.Dashed("", pt{X: 440, Y: 150}, pt{X: 440, Y: 200})
	c.Dashed("", pt{X: 520, Y: 150}, pt{X: 520, Y: 200})
	return c
}

// askTone is green for a step that reads Postgres and blue for one that uses the search index.
func askTone(step int) draw.Tone {
	if step == 1 || step == 3 {
		return draw.Agent
	}
	return draw.Store
}

// askPhone is ask for a phone.
func askPhone(p *phone) {
	p.Quote(draw.People, "", "“Which [chat tool] did [Globex] use [in March]?”", "")
	p.Card(draw.Plain, "", [2]string{"chat tool", "a kind of link"}, [2]string{"Globex", "a thing"},
		[2]string{"in March", "a time in the world"})
	for i, s := range askSteps {
		p.Down("")
		p.Box(askTone(i), s[0], s[1])
	}
	p.Down("")
	p.Box(draw.Plain, "Globex used Slack in March 2026. [1]",
		"Every sentence of an answer points at a fact on record. If there is none, the answer says so.")
	p.Down("")
	p.Quote(draw.Source, "[1] Call with Globex, 1 February 2026", "“[Our alerts all go to Slack.]”",
		"Click it to open the call at this sentence.")
	p.Say(draw.Small, "Green steps read Postgres, which is always exact. Blue steps use the search index.")
}

// proofPhone is proof for a phone.
func proofPhone(p *phone) {
	p.Box(draw.Agent, "Is a piston part of a vehicle? Yes.", "Every car is a vehicle, so parts of cars count.")
	p.Say(draw.Small, "because")
	p.Box(draw.Store, "A car is a kind of vehicle", "from the ontology")
	p.Box(draw.Agent, "A piston is part of a car", "A part of a part is a part.")
	p.Say(draw.Small, "because")
	p.Box(draw.Store, "A piston is part of an engine", "stated by Ana")
	p.Box(draw.Store, "An engine is part of a car", "stated by Ana")
	p.Say(draw.Small, "Blue follows from what is below it.")
}

// filesPhone is files for a phone.
func filesPhone(p *phone) {
	for i, s := range fileSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Skip()
	p.Say(draw.Small, "Some files go no further than Read:")
	p.Box(draw.Quiet, "Refused, with the reason", "A scan without text, a password, an old .doc file")
	p.Box(draw.Quiet, "Recognised", "The same file adds nothing. A changed one is a new revision.")
}

// doors are the ways into Argus: who comes, through what, and what for.
var doors = [][3]string{
	{"A person", "The workbench", "look, ask, correct"},
	{"Your agent", "MCP", "ask, suggest, change what its role allows"},
	{"Your program", "gRPC or JSON", "add files, read facts, follow changes"},
	{"A queue", "Kafka", "bring entries in, for as long as Argus runs"},
	{"An exact question", "SPARQL", "at any day, now or in the past"},
	{"Another system", "Exports", "OWL, SHACL, JSON Schema, LinkML"},
}

// waysIn shows who reaches Argus through what. All of them see the same live data.
func waysIn() *canvas {
	c := draw.New(960, 506, "Six ways into the same live data")
	for i, d := range doors {
		y := 30 + float64(i)*66
		tone := draw.Plain
		if i == 0 {
			tone = draw.People
		}
		if i == 1 {
			tone = draw.Agent
		}
		a := c.Box(30, y, 220, 54, tone, d[0])
		b := c.Box(320, y, 220, 54, draw.Plain, d[1])
		c.Across("", a.Right(0), b.X)
		c.Text(566, y+32, draw.Body, d[2])
	}
	c.Box(30, 432, 900, 46, draw.Store, "The same facts with the same history, whichever way you come in")
	return c
}

// waysInPhone is waysIn for a phone.
func waysInPhone(p *phone) {
	for _, d := range doors {
		p.Card(draw.Plain, d[0], [2]string{"comes through", d[1]}, [2]string{"to", d[2]})
	}
	p.Down("")
	p.Box(draw.Store, "The same facts with the same history, whichever way you come in")
}

// replies are the three answers of the reasoner to a yes or no question.
var replies = []struct {
	tone              draw.Tone
	name, when, proof string
}{
	{draw.Store, "Yes", "It follows from what is on record.", "with the proof, step by step"},
	{draw.Plain, "No", "It would contradict what is on record.", "with the reason why it cannot be"},
	{draw.Quiet, "Not known", "Neither follows. Something is missing.", "with what would make it a yes"},
}

// threeReplies shows that something missing is never a no.
func threeReplies() *canvas {
	c := draw.New(960, 300, "The reasoner answers yes, no or not known")
	q := c.Box(30, 111, 220, 78, draw.Plain, "“Is a piston part of a vehicle?”")
	for i, r := range replies {
		y := 30 + float64(i)*84
		b := c.Box(330, y, 340, 72, r.tone, r.name, r.when)
		c.Arrow("", q.Right(0), pt{X: 290, Y: 150}, pt{X: 290, Y: y + 36}, b.Left(0))
		c.Text(694, y+41, draw.Small, r.proof)
	}
	return c
}

// threeRepliesPhone is threeReplies for a phone.
func threeRepliesPhone(p *phone) {
	p.Box(draw.Plain, "“Is a piston part of a vehicle?”")
	p.Branch(func() {
		for _, r := range replies {
			p.Box(r.tone, r.name, r.when, "It comes "+r.proof+".")
		}
	})
}

// The diagrams of docs/pages/ontology.html: how an ontology is read and written without replaying its history.

// ontologyRead follows one read of the ontology, from the usual case to the rarest.
func ontologyRead() *canvas {
	c := draw.New(960, 330, "One read of the ontology")
	read := c.Box(30, 60, 170, 80, draw.Plain, "A read", "“the ontology, please”")
	mem := c.Box(270, 60, 270, 80, draw.Store, "Copy in memory", "the whole ontology, as last read")
	ask := c.Box(630, 60, 300, 80, draw.Agent, "Ask the change log", "Is there anything after change 1,204?")
	c.Across("", read.Right(0), mem.X)
	c.Across("", mem.Right(0), ask.X)
	c.Box(30, 210, 270, 90, draw.Plain, "Nothing new", "The copy is the answer. This is nearly every read.")
	c.Box(345, 210, 270, 90, draw.Plain, "A few new changes", "Apply only those, keep the result for the next read.")
	c.Box(660, 210, 270, 90, draw.Plain, "No copy in memory", "Load the stored copy from Postgres, then the same.")
	c.Rule(pt{X: 795, Y: 140}, pt{X: 795, Y: 175}, pt{X: 165, Y: 175})
	for _, x := range []float64{165, 480, 795} {
		c.Down("", pt{X: x, Y: 175}, 210)
	}
	return c
}

// ontologyCopies shows the change log and which full copies of the ontology are kept beside it.
func ontologyCopies() *canvas {
	c := draw.New(960, 340, "Every change stores the whole ontology, and older copies thin out")
	c.Text(30, 74, draw.Strong, "Change log")
	c.Text(30, 95, draw.Small, "kept for good")
	for i := range 30 {
		c.Shape(190+float64(i)*24.8, 56, 18, 44, draw.Plain, "change")
	}
	c.Text(30, 184, draw.Strong, "Full copies")
	c.Text(30, 205, draw.Small, "made with the change")
	for i := range 3 {
		c.Box(190+float64(i)*248, 156, 116, 60, draw.Store, "Kept")
	}
	c.Box(814, 156, 116, 60, draw.Store, "Newest")
	for _, x := range []float64{199, 447, 695, 918} {
		c.Down("", pt{X: x, Y: 100}, 156)
	}
	c.Box(30, 250, 435, 64, draw.Plain, "Reading today's version", "The newest copy is the answer.")
	c.Box(495, 250, 435, 64, draw.Plain, "Reading an old version", "The kept copy before it, plus a few changes.")
	return c
}

// speeds are read times before and after, as steps of ten and as measured.
var speeds = []struct {
	name          string
	before, after float64
	was, is       string
}{
	{"100 changes", 1.68, 0.77, "5 ms", "0.6 ms"},
	{"1,000 changes", 3.08, 0.98, "120 ms", "1 ms"},
	{"10,000 changes", 5.04, 1.42, "11 s", "2.6 ms"},
}

// ontologySpeed compares the time of one read before and after, on a scale where each step is ten times the last.
func ontologySpeed() *canvas {
	c := draw.New(960, 372, "Time to read the latest ontology, before and after")
	const left, decade = 250, 132.0
	for i, l := range []string{"0.1 ms", "1 ms", "10 ms", "100 ms", "1 s", "10 s"} {
		x := left + float64(i)*decade
		c.Text(x+5, 50, draw.Small, l)
		c.Rule(pt{X: x, Y: 38}, pt{X: x, Y: 316})
	}
	for i, r := range speeds {
		y := 66 + float64(i)*84
		c.Text(30, y+36, draw.Strong, r.name)
		c.Bar(left, y, r.before*decade, 26, draw.People)
		c.Bar(left, y+32, r.after*decade, 26, draw.Store)
		c.Text(170, y+18, draw.Small, r.was)
		c.Text(170, y+50, draw.Small, r.is)
	}
	c.Note(30, 346, 900, draw.Small, "Rose is before, green is after. Each step to the right is ten times longer.")
	return c
}

// plannedChange shows an edit that would clash with a change planned for a later day.
func plannedChange() *canvas {
	c := draw.New(960, 336, "An edit that clashes with a planned change")
	c.Text(200, 48, draw.Strong, "June")
	c.Text(605, 48, draw.Strong, "From 1 July")
	c.Rule(pt{X: 590, Y: 34}, pt{X: 590, Y: 206})
	c.Text(30, 98, draw.Strong, "Planned")
	c.Box(200, 66, 380, 60, draw.Store, "Customer")
	c.Box(600, 66, 330, 60, draw.Store, "Account", "the class gets a new name")
	c.Text(30, 170, draw.Strong, "Later edit")
	c.Box(200, 144, 380, 60, draw.Agent, "Add a class “Account”", "fine today")
	c.Box(600, 144, 330, 60, draw.Quiet, "Two classes “Account”", "not allowed")
	c.Box(200, 236, 380, 70, draw.Plain, "The edit is refused", "Whoever made it is told why, right away.")
	c.Box(600, 236, 330, 70, draw.People, "An agent's edit goes to review", "A person has the last word.")
	c.Down("", pt{X: 390, Y: 204}, 236)
	c.Across("", pt{X: 580, Y: 271}, 600)
	return c
}

// ontologyReadPhone is ontologyRead for a phone.
func ontologyReadPhone(p *phone) {
	p.Box(draw.Plain, "A read", "“the ontology, please”")
	p.Down("")
	p.Box(draw.Store, "Copy in memory", "the whole ontology, as last read")
	p.Down("")
	p.Box(draw.Agent, "Ask the change log", "Is there anything after change 1,204?")
	p.Branch(func() {
		p.Box(draw.Plain, "Nothing new", "The copy is the answer. This is nearly every read.")
		p.Box(draw.Plain, "A few new changes", "Apply only those, keep the result for the next read.")
		p.Box(draw.Plain, "No copy in memory", "Load the stored copy from Postgres, then the same.")
	})
}

// ontologyCopiesPhone is ontologyCopies for a phone.
func ontologyCopiesPhone(p *phone) {
	r := p.Reserve(214)
	p.Text(r.X, r.Y+16, draw.Strong, "Change log")
	p.Text(r.X+110, r.Y+16, draw.Small, "kept for good")
	for i := range 18 {
		p.Shape(r.X+float64(i)*17, r.Y+28, 12, 36, draw.Plain, "change")
	}
	for i, name := range []string{"Kept", "Kept", "Newest"} {
		x := r.X + float64(i)*(r.W-97)/2
		p.Canvas.Box(x, r.Y+104, 97, 48, draw.Store, name)
		p.Canvas.Down("", pt{X: r.X + 6 + []float64{0, 7, 17}[i]*17, Y: r.Y + 64}, r.Y+104)
	}
	p.Text(r.X, r.Y+180, draw.Strong, "Full copies")
	p.Text(r.X, r.Y+200, draw.Small, "made with the change")
	p.Box(draw.Plain, "Reading today's version", "The newest copy is the answer.")
	p.Box(draw.Plain, "Reading an old version", "The kept copy before it, plus a few changes.")
}

// ontologySpeedPhone is ontologySpeed for a phone.
func ontologySpeedPhone(p *phone) {
	for _, s := range speeds {
		r := p.Reserve(98)
		p.Text(r.X, r.Y+16, draw.Strong, s.name)
		for j, b := range []struct {
			tone  draw.Tone
			size  float64
			label string
		}{{draw.People, s.before, s.was}, {draw.Store, s.after, s.is}} {
			y := r.Y + 28 + float64(j)*32
			p.Bar(r.X, y, b.size*52, 26, b.tone)
			p.Text(r.X+8+b.size*52, y+18, draw.Small, b.label)
		}
	}
	p.Say(draw.Small, "Rose is before, green is after. A bar is always the same "+
		"bit longer when the time is ten times longer.")
}

// plannedChangePhone is plannedChange for a phone.
func plannedChangePhone(p *phone) {
	p.Area("Planned", func() {
		p.Card(draw.Store, "", [2]string{"June", "Customer"},
			[2]string{"From 1 July", "Account, the class gets a new name"})
	})
	p.Area("Later edit", func() {
		p.Card(draw.Agent, "", [2]string{"June", "Add a class “Account”, fine today"},
			[2]string{"From 1 July", "Two classes “Account”, not allowed"})
	})
	p.Down("")
	p.Box(draw.Plain, "The edit is refused", "Whoever made it is told why, right away.")
	p.Down("")
	p.Box(draw.People, "An agent's edit goes to review", "A person has the last word.")
}

// neededParts are the way of a new word into the ontology.
var neededParts = []part{
	{draw.Agent, "A new word", "“warehouse”, said about Lyon and Gent"},
	{draw.Plain, "Enough evidence?", "2 examples in 2 documents"},
	{draw.Store, "A new class", "in the next version, and undo takes it back"},
	{draw.Quiet, "It waits", "Its source lists it, and the next look counts again"},
}

// neededGrows is how many documents have to say so as they become more, with the share of 5% and without.
var neededGrows = []part{
	{draw.Plain, "20 documents", "2 have to say so, with 5% too"},
	{draw.Plain, "100 documents", "2, or 5 with 5%"},
	{draw.Plain, "1,000 documents", "2, or 50 with 5%"},
}

// evidenceNeeded shows what a word has to bring to become a class, and how the limit can grow.
func evidenceNeeded() *canvas {
	c := draw.New(960, 330, "How a new word becomes a class")
	at := func(x, y, w, h float64, p part) draw.Rect { return c.Box(x, y, w, h, p.tone, p.name, p.text) }
	word, ask := at(30, 30, 250, 90, neededParts[0]), at(330, 30, 230, 90, neededParts[1])
	yes, no := at(660, 14, 270, 76, neededParts[2]), at(660, 116, 270, 76, neededParts[3])
	c.Across("", word.Right(0), ask.X)
	c.Across("yes", ask.Right(-14), yes.X)
	c.Arrow("no", ask.Bottom(0), pt{X: ask.Bottom(0).X, Y: 154}, no.Left(0))
	for i, p := range neededGrows {
		at(30+float64(i)*305, 224, 290, 76, p)
	}
	return c
}

// evidenceNeededPhone is evidenceNeeded for a phone.
func evidenceNeededPhone(p *phone) {
	for i, s := range neededParts[:2] {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Branch(func() {
		p.Box(neededParts[2].tone, "Yes: "+neededParts[2].name, neededParts[2].text)
		p.Box(neededParts[3].tone, "No: "+neededParts[3].name, neededParts[3].text)
	})
	p.Skip()
	for _, s := range neededGrows {
		p.Box(s.tone, s.name, s.text)
	}
}

// shareScores are how right the classes were with slips in the texts, for the fixed limit and two shares.
var shareScores = []struct {
	name   string
	scores [3]float64
}{
	{"Insurance, 143 documents", [3]float64{0.80, 0.92, 1.00}},
	{"Software, 151 documents", [3]float64{0.67, 0.76, 0.90}},
	{"Insurance, 443 documents", [3]float64{0.65, 0.85, 0.92}},
	{"Software, 451 documents", [3]float64{0.60, 0.70, 0.90}},
}

// shareTones and shareNames are the three limits that were compared.
var (
	shareTones = []draw.Tone{draw.People, draw.Agent, draw.Store}
	shareNames = []string{"2 documents", "2%", "5%"}
)

// shareNote says how to read the scores.
const shareNote = "1.00 is every class found and none too many. Made-up documents with made-up slips."

// evidenceShare compares the classes found with a fixed limit and with one that grows.
func evidenceShare() *canvas {
	c := draw.New(960, 470, "How right the classes are when one word in 20 is misread")
	for i, s := range shareScores {
		y := 24 + float64(i)*104
		c.Text(30, y+48, draw.Strong, s.name)
		for j, v := range s.scores {
			c.Text(260, y+float64(j)*28+17, draw.Small, shareNames[j])
			c.Bar(350, y+float64(j)*28, v*520, 22, shareTones[j])
			c.Text(360+v*520, y+float64(j)*28+17, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	c.Note(30, 452, 900, draw.Small, shareNote)
	return c
}

// evidenceSharePhone is evidenceShare for a phone.
func evidenceSharePhone(p *phone) {
	for _, s := range shareScores {
		r := p.Reserve(120)
		p.Text(r.X, r.Y+16, draw.Strong, s.name)
		for j, v := range s.scores {
			y := r.Y + 28 + float64(j)*28
			p.Text(r.X, y+17, draw.Small, shareNames[j])
			p.Bar(r.X+90, y, v*170, 22, shareTones[j])
			p.Text(r.X+98+v*170, y+17, draw.Small, fmt.Sprintf("%.2f", v))
		}
	}
	p.Say(draw.Small, shareNote)
}

// checkupParts are what the checkup compares and what comes of it.
var checkupParts = []part{
	{draw.Store, "Your facts", "how each class and property is really used"},
	{draw.Plain, "Checkup", "Counts, and asks no model"},
	{draw.People, "You decide", "You see how many facts speak for it"},
	{draw.Store, "Apply", "The ontology changes, and undo takes it back"},
	{draw.Quiet, "Set aside", "It is not shown again"},
}

// checkupFinds are examples of what it finds.
var checkupFinds = []part{
	{draw.Plain, "One class, two things", "half have an email, half a tax number"},
	{draw.Plain, "One value at a time", "nobody ever has two plans at once"},
	{draw.Plain, "A short list", "gold, silver or bronze, 200 times"},
	{draw.Plain, "Facts that wait", "nine say that a partner owns it"},
}

// checkup shows how facts speak for a change of the ontology.
func checkup() *canvas {
	c := draw.New(960, 330, "The facts say what is wrong with the ontology")
	at := func(x, y, w float64, p part) draw.Rect { return c.Box(x, y, w, 90, p.tone, p.name, p.text) }
	facts, check := at(30, 30, 230, checkupParts[0]), at(300, 30, 200, checkupParts[1])
	you := at(540, 30, 180, checkupParts[2])
	c.Across("", facts.Right(0), check.X)
	c.Across("", check.Right(0), you.X)
	yes := c.Box(750, 14, 180, 96, checkupParts[3].tone, checkupParts[3].name, checkupParts[3].text)
	no := c.Box(750, 128, 180, 66, checkupParts[4].tone, checkupParts[4].name, checkupParts[4].text)
	c.Across("", you.Right(-14), yes.X)
	c.Arrow("", you.Bottom(0), pt{X: you.Bottom(0).X, Y: 161}, no.Left(0))
	for i, p := range checkupFinds {
		c.Box(30+float64(i)*228, 220, 216, 80, p.tone, p.name, p.text)
	}
	return c
}

// checkupPhone is checkup for a phone.
func checkupPhone(p *phone) {
	for i, s := range checkupParts[:3] {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Down("")
	for _, s := range checkupParts[3:] {
		p.Box(s.tone, s.name, s.text)
	}
	p.Skip()
	for _, s := range checkupFinds {
		p.Box(s.tone, s.name, s.text)
	}
}

// phaseSteps are the three stages of a property that goes away.
var phaseSteps = []part{
	{draw.Store, "In use", "Agents file seats under “seat count”"},
	{draw.People, "Phased out", "You say why, until when, and what to use instead: “licenses”"},
	{draw.Quiet, "Gone", "One press merges what is left into “licenses”"},
}

// phaseMeans is what holds between the two days.
var phaseMeans = []part{
	{draw.Agent, "Agents write “licenses”", "also when a text says “seat count”"},
	{draw.Store, "Old facts stay", "and are found and answered as before"},
	{draw.Plain, "The checkup tells you", "when nothing is left or the day has come"},
}

// phaseOut shows how a property leaves without breaking anything.
func phaseOut() *canvas {
	c := draw.New(960, 300, "A property that is phased out")
	var boxes []draw.Rect
	for i, p := range phaseSteps {
		boxes = append(boxes, c.Box(30+float64(i)*315, 30, 270, 90, p.tone, p.name, p.text))
	}
	c.Across("", boxes[0].Right(0), boxes[1].X)
	c.Across("", boxes[1].Right(0), boxes[2].X)
	for i, p := range phaseMeans {
		b := c.Box(30+float64(i)*315, 180, 270, 90, p.tone, p.name, p.text)
		c.Arrow("", pt{X: 480, Y: 120}, pt{X: 480, Y: 150}, pt{X: b.Top(0).X, Y: 150}, b.Top(0))
	}
	return c
}

// phaseOutPhone is phaseOut for a phone.
func phaseOutPhone(p *phone) {
	p.Box(phaseSteps[0].tone, phaseSteps[0].name, phaseSteps[0].text)
	p.Down("")
	p.Box(phaseSteps[1].tone, phaseSteps[1].name, phaseSteps[1].text)
	p.Down("")
	for _, s := range phaseMeans {
		p.Box(s.tone, s.name, s.text)
	}
	p.Down("")
	p.Box(phaseSteps[2].tone, phaseSteps[2].name, phaseSteps[2].text)
}

// goodSteps are the life of a value whose property says for how long it stays good.
var goodSteps = []part{
	{draw.Store, "March 2025", "A release says that Ann is head of sales"},
	{draw.Plain, "365 days pass", "No document says it again, and nobody looks at it"},
	{draw.People, "Review asks you", "Is it still true?"},
}

// goodAnswers are what a person can say.
var goodAnswers = []part{
	{draw.People, "Accept", "Good for another 365 days"},
	{draw.People, "Correct", "The new value takes its place"},
}

// goodFor shows how a value comes back to the queue.
func goodFor() *canvas {
	c := draw.New(960, 270, "“position” stays good for 365 days")
	at := func(x, y, w float64, p part) draw.Rect { return c.Box(x, y, w, 84, p.tone, p.name, p.text) }
	said, past := at(30, 93, 220, goodSteps[0]), at(290, 93, 220, goodSteps[1])
	asks := at(550, 93, 160, goodSteps[2])
	c.Across("", said.Right(0), past.X)
	c.Across("", past.Right(0), asks.X)
	still, new := at(750, 30, 180, goodAnswers[0]), at(750, 156, 180, goodAnswers[1])
	c.Arrow("", asks.Right(0), pt{X: 730, Y: 135}, pt{X: 730, Y: still.Left(0).Y}, still.Left(0))
	c.Arrow("", asks.Right(0), pt{X: 730, Y: 135}, pt{X: 730, Y: new.Left(0).Y}, new.Left(0))
	return c
}

// goodForPhone is goodFor for a phone.
func goodForPhone(p *phone) {
	for i, s := range goodSteps {
		if i > 0 {
			p.Down("")
		}
		p.Box(s.tone, s.name, s.text)
	}
	p.Down("")
	for _, s := range goodAnswers {
		p.Box(s.tone, s.name, s.text)
	}
}
