// Command diagrams draws every diagram in docs/diagrams. Run it after changing a drawing, and with -check in CI.
//
// Each file next to this one holds the diagrams of one or two docs. A diagram is a function that places things by
// hand on a canvas 960 wide, so that text has the same size in all of them. See the package tools/draw.
package main

import "github.com/gstamatakis95/argus-core/tools/draw"

// Short names for what every drawing uses.
type (
	canvas = draw.Canvas
	pt     = draw.Point
)

// book lists every diagram by file name.
var book = draw.Book{
	"overview":           overview,
	"ontology-and-facts": ontologyAndFacts,
	"pipeline":           pipeline,
	"three-readings":     threeReadings,
	"same-thing":         sameThing,
	"two-times":          twoTimes,
	"change-correction":  changeOrCorrection,
	"review":             review,
	"learning":           learning,
	"suggestions":        suggestions,
	"alerts":             alerts,
	"ask":                ask,
	"answer-tests":       answerTests,
	"answer-tests-sight": answerTestsSight,
	"proof":              proof,
	"files":              files,
	"standards":          standards,
	"domains":            domains,
	"settings":           settings,
	"jobs":               jobs,
	"embedding":          embedding,
	"llm-gateway":        gatewayPath,
	"swapping":           swapping,
	"golden":             golden,
	"pull-request":       pullRequest,
	"tiers":              tiers,
	"published":          published,
	"ontology-read":      ontologyRead,
	"ontology-copies":    ontologyCopies,
	"ontology-speed":     ontologySpeed,
	"planned-change":     plannedChange,
	"algorithm-steps":    algorithmSteps,
	"algorithm-decides":  algorithmDecides,
	"layers":             layers,
	"new-document":       newDocument,
	"bench-loop":         benchLoop,
	"bench-side-by-side": benchSideBySide,
	"clone-moments":      cloneMoments,
	"clone-steps":        cloneSteps,
	"rules-path":         rulesPath,
	"rules-file":         rulesFile,
	"rules-safe":         rulesSafe,
	"rules-borders":      rulesBorders,
	"rules-states":       rulesStates,
}

// main draws the book.
func main() { book.Main("docs/diagrams") }
