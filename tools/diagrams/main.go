// Command diagrams draws every diagram in docs/diagrams. Run it after changing a drawing, and with -check in CI.
//
// Each file next to this one holds the diagrams of one or two docs. A diagram is two functions: the wide one places
// things by hand on a canvas 960 wide, and the one for a phone writes the same content from top to bottom. The texts
// they share are declared once, above them. See the package tools/draw.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// Short names for what every drawing uses.
type (
	canvas = draw.Canvas
	phone  = draw.Phone
	pt     = draw.Point
)

// book lists every diagram by file name.
var book = draw.Book{
	"overview":           {Wide: overview, Phone: overviewPhone},
	"ontology-and-facts": {Wide: ontologyAndFacts, Phone: ontologyAndFactsPhone},
	"pipeline":           {Wide: pipeline, Phone: pipelinePhone},
	"three-readings":     {Wide: threeReadings, Phone: threeReadingsPhone},
	"same-thing":         {Wide: sameThing, Phone: sameThingPhone},
	"two-times":          {Wide: twoTimes, Phone: twoTimesPhone},
	"changelog":          {Wide: changelog, Phone: changelogPhone},
	"change-correction":  {Wide: changeOrCorrection, Phone: changeOrCorrectionPhone},
	"review":             {Wide: review, Phone: reviewPhone},
	"merging":            {Wide: merging, Phone: mergingPhone},
	"learning":           {Wide: learning, Phone: learningPhone},
	"agent-checks":       {Wide: agentChecks, Phone: agentChecksPhone},
	"agent-builds":       {Wide: agentBuilds, Phone: agentBuildsPhone},
	"agent-ways":         {Wide: agentWaysWide, Phone: agentWaysPhone},
	"suggestions":        {Wide: suggestions, Phone: suggestionsPhone},
	"alerts":             {Wide: alerts, Phone: alertsPhone},
	"ask":                {Wide: ask, Phone: askPhone},
	"ask-options":        {Wide: askOptions, Phone: askOptionsPhone},
	"reflect":            {Wide: reflects, Phone: reflectsPhone},
	"answer-tests":       {Wide: answerTests, Phone: answerTestsPhone},
	"answer-tests-sight": {Wide: answerTestsSight, Phone: answerTestsSightPhone},
	"proof":              {Wide: proof, Phone: proofPhone},
	"files":              {Wide: files, Phone: filesPhone},
	"standards":          {Wide: standards, Phone: standardsPhone},
	"take-over":          {Wide: takeOver, Phone: takeOverPhone},
	"domains":            {Wide: domains, Phone: domainsPhone},
	"settings":           {Wide: settings, Phone: settingsPhone},
	"jobs":               {Wide: jobs, Phone: jobsPhone},
	"embedding":          {Wide: embedding, Phone: embeddingPhone},
	"llm-gateway":        {Wide: gatewayPath, Phone: gatewayPathPhone},
	"on-one-machine":     {Wide: oneMachine, Phone: oneMachinePhone},
	"telemetry":          {Wide: telemetryPath, Phone: telemetryPathPhone},
	"trace":              {Wide: oneTrace, Phone: oneTracePhone},
	"swapping":           {Wide: swapping, Phone: swappingPhone},
	"golden":             {Wide: golden, Phone: goldenPhone},
	"pull-request":       {Wide: pullRequest, Phone: pullRequestPhone},
	"tiers":              {Wide: tiers, Phone: tiersPhone},
	"readings-agree":     {Wide: readingsAgree, Phone: readingsAgreePhone},
	"published":          {Wide: published, Phone: publishedPhone},
	"ontology-read":      {Wide: ontologyRead, Phone: ontologyReadPhone},
	"ontology-copies":    {Wide: ontologyCopies, Phone: ontologyCopiesPhone},
	"ontology-speed":     {Wide: ontologySpeed, Phone: ontologySpeedPhone},
	"planned-change":     {Wide: plannedChange, Phone: plannedChangePhone},
	"algorithm-steps":    {Wide: algorithmSteps, Phone: algorithmStepsPhone},
	"algorithm-decides":  {Wide: algorithmDecides, Phone: algorithmDecidesPhone},
	"profile":            {Wide: profileDiagram, Phone: profileDiagramPhone},
	"layers":             {Wide: layers, Phone: layersPhone},
	"entries-load":       {Wide: entriesLoad, Phone: entriesLoadPhone},
	"ref-kinds":          {Wide: refKinds, Phone: refKindsPhone},
	"ref-fold":           {Wide: refFold, Phone: refFoldPhone},
	"entries-windows":    {Wide: entriesWindows, Phone: entriesWindowsPhone},
	"entries-answer":     {Wide: entriesAnswer, Phone: entriesAnswerPhone},
	"new-document":       {Wide: newDocument, Phone: newDocumentPhone},
	"bench-loop":         {Wide: benchLoop, Phone: benchLoopPhone},
	"bench-locomo":       {Wide: benchLoCoMo, Phone: benchLoCoMoPhone},
	"bench-side-by-side": {Wide: benchSideBySide, Phone: benchSideBySidePhone},
	"livedoc-parts":      {Wide: livedocParts, Phone: livedocPartsPhone},
	"livedoc-refresh":    {Wide: livedocRefresh, Phone: livedocRefreshPhone},
	"livedoc-versions":   {Wide: livedocVersions, Phone: livedocVersionsPhone},
	"clone-moments":      {Wide: cloneMoments, Phone: cloneMomentsPhone},
	"clone-steps":        {Wide: cloneSteps, Phone: cloneStepsPhone},
	"sample-life":        {Wide: sampleLife, Phone: sampleLifePhone},
	"sample-story":       {Wide: sampleStory, Phone: sampleStoryPhone},
	"rules-path":         {Wide: rulesPath, Phone: rulesPathPhone},
	"rules-file":         {Wide: rulesFile, Phone: rulesFilePhone},
	"rules-safe":         {Wide: rulesSafe, Phone: rulesSafePhone},
	"rules-borders":      {Wide: rulesBorders, Phone: rulesBordersPhone},
	"getting-in":         {Wide: gettingIn, Phone: gettingInPhone},
	"agent-connects":     {Wide: agentConnects, Phone: agentConnectsPhone},
	"agent-undo":         {Wide: agentUndo, Phone: agentUndoPhone},
	"agent-test":         {Wide: agentTest, Phone: agentTestPhone},
	"ways-in":            {Wide: waysIn, Phone: waysInPhone},
	"screens":            {Wide: screens, Phone: screensPhone},
	"screen-parts":       {Wide: screenParts, Phone: screenPartsPhone},
	"act-or-ask":         {Wide: actOrAsk, Phone: actOrAskPhone},
	"ui-cover":           {Wide: uiCover, Phone: uiCoverPhone},
	"review-flow":        {Wide: reviewFlow, Phone: reviewFlowPhone},
	"three-replies":      {Wide: threeReplies, Phone: threeRepliesPhone},
	"records":            {Wide: records, Phone: recordsPhone},
	"budget":             {Wide: budget, Phone: budgetPhone},
	"prompts":            {Wide: prompts, Phone: promptsPhone},
	"guidance-layers":    {Wide: guidanceLayers, Phone: guidanceLayersPhone},
	"rate-limits":        {Wide: rateLimits, Phone: rateLimitsPhone},
	"same-tests":         {Wide: sameTests, Phone: sameTestsPhone},
	"reranker":           {Wide: reranker, Phone: rerankerPhone},
	"without-model":      {Wide: withoutModel, Phone: withoutModelPhone},
	"packages":           {Wide: packageLayers, Phone: packageLayersPhone},
	"access-model":       {Wide: accessModel, Phone: accessModelPhone},
	"access-roles":       {Wide: accessLadder, Phone: accessLadderPhone},
	"access-check":       {Wide: accessCheck, Phone: accessCheckPhone},
	"sign-in":            {Wide: signIn, Phone: signInPhone},
	"rules-states":       {Wide: rulesStates, Phone: rulesStatesPhone},
}

// main draws the book.
func main() { book.Main("docs/diagrams", ".") }
