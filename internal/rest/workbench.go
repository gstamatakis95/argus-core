// The routes behind the workbench screens (workbench.py): browse, search and correct.

package rest

import "github.com/gstamatakis95/argus-knowledge-base/ports/access"

// workbenchRoutes registers the /ui read models and edits.
func (g *API) workbenchRoutes() {
	g.handle("GET /ui/summary", access.OntologyRead, g.summary)
	g.handle("GET /ui/graph", access.OntologyRead, g.graph)
	g.handle("GET /ui/elements/{id}", access.OntologyRead, g.element)
	g.handle("GET /ui/entities", access.OntologyRead, g.entitiesRoute)
	g.handle("POST /ui/entities", access.SourcesUpload, g.undoable(g.addEntity))
	g.handle("POST /ui/entities/merge", access.ReviewDecide, g.undoable(g.mergeMany))
	g.handle("POST /ui/entities/retype", access.ReviewDecide, g.undoable(g.retypeMany))
	g.handle("POST /ui/entities/not-duplicate", access.ReviewDecide, g.undoable(g.notDuplicate))
	g.handle("GET /ui/entities/{id}", access.OntologyRead, g.entity)
	g.handle("PATCH /ui/entities/{id}", access.ReviewDecide, g.undoable(g.patchEntity))
	g.handle("GET /ui/facts", access.OntologyRead, g.factsRoute)
	g.handle("POST /ui/facts", access.SourcesUpload, g.undoable(g.addFact))
	g.handle("POST /ui/facts/read", access.SourcesUpload, g.addFacts)
	g.handle("GET /ui/facts/{id}", access.OntologyRead, g.factRoute)
	g.handle("POST /ui/facts/{id}/edit", access.ReviewDecide, g.undoable(g.editFact))
	g.handle("GET /ui/queue", access.OntologyRead, g.queueRoute)
	g.handle("GET /ui/changesets", access.OntologyRead, g.uiChangesets)
	g.handle("GET /ui/changesets/{id}", access.OntologyRead, g.uiChangeset)
	g.handle("GET /ui/documents", access.OntologyRead, g.documentsRoute)
	g.handle("GET /ui/documents/{id}", access.OntologyRead, g.documentRoute)
	g.handle("GET /ui/search", access.OntologyRead, g.uiSearch)
	g.handle("GET /ui/history", access.OntologyRead, g.historyRoute)
	g.handle("GET /ui/rules", access.OntologyRead, g.rules)
	g.handle("GET /ui/versions", access.OntologyRead, g.uiVersions)
}
