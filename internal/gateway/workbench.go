// The routes behind the workbench screens (workbench.py): browse, search and correct.

package gateway

// workbenchRoutes registers the /ui read models and edits.
func (g *Gateway) workbenchRoutes() {
	g.handle("GET /ui/summary", g.summary)
	g.handle("GET /ui/graph", g.graph)
	g.handle("GET /ui/elements/{id}", g.element)
	g.handle("GET /ui/entities", g.entitiesRoute)
	g.handle("POST /ui/entities", g.addEntity)
	g.handle("POST /ui/entities/merge", g.mergeMany)
	g.handle("POST /ui/entities/retype", g.retypeMany)
	g.handle("POST /ui/entities/not-duplicate", g.notDuplicate)
	g.handle("GET /ui/entities/{id}", g.entity)
	g.handle("PATCH /ui/entities/{id}", g.patchEntity)
	g.handle("GET /ui/facts", g.factsRoute)
	g.handle("POST /ui/facts", g.addFact)
	g.handle("GET /ui/facts/{id}", g.factRoute)
	g.handle("POST /ui/facts/{id}/edit", g.editFact)
	g.handle("GET /ui/queue", g.queueRoute)
	g.handle("GET /ui/changesets", g.uiChangesets)
	g.handle("GET /ui/changesets/{id}", g.uiChangeset)
	g.handle("GET /ui/documents", g.documentsRoute)
	g.handle("GET /ui/documents/{id}", g.documentRoute)
	g.handle("GET /ui/search", g.uiSearch)
	g.handle("GET /ui/history", g.historyRoute)
	g.handle("GET /ui/rules", g.rules)
	g.handle("GET /ui/versions", g.uiVersions)
}
