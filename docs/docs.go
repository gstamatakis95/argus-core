// Package docs embeds the guides of this folder with their pictures, so that a running argus shows them at /docs
// without a network.
package docs

import (
	"embed"
)

// Files holds the guides, their menu (site.json), the diagrams and the screenshots that the guides show.
//
//go:embed pages/*.html site.json diagrams/*.svg
//go:embed img/active/03-queue.png img/active/04-suggestions.png img/automations/form.png img/automations/why.png
//go:embed img/drop/02-progress.png img/drop/spreadsheet.png img/drop/add-text.png
//go:embed img/timeline/timeline-world.png img/timeline/changelog.png
//go:embed img/workbench/connect-agent.png img/workbench/whole-prompt.png img/workbench/merge.png
//go:embed img/workbench/checkup.png img/workbench/phase-out.png img/workbench/fresh-look.png
//go:embed img/workbench/split.png img/workbench/split-part.png img/workbench/bring-in.png
//go:embed img/workbench/sign-in.png img/workbench/graph-folded.png img/ask/search-options.png img/ask/overview.png
//go:embed img/workbench/entity.png img/workbench/graph-whole.png img/workbench/glossary.png
//go:embed img/checks/01-progress.png img/checks/02-trust.png img/checks/03-history.png
//go:embed img/clusters/01-topics.png img/clusters/02-pattern.png img/clusters/03-over-time.png
//go:embed img/clusters/04-number.png img/themes/list.png img/themes/one.png
//go:embed img/pipeline/01-stages.png img/pipeline/02-explain.png img/pipeline/03-walk.png
//go:embed img/pipeline/04-document.png img/pipeline/05-ontology.png img/pipeline/06-groups.png
//go:embed img/pipeline/07-levels.png img/pipeline/08-same.png img/pipeline/09-compare.png
//go:embed img/taxonomies/01-tree.png img/taxonomies/02-subject.png img/taxonomies/03-preview.png
//go:embed img/records/01-records.png img/records/04-mapping.png
//go:embed img/models/ask.png img/models/everybody.png img/models/providers.png img/models/provider.png
//go:embed img/livedocs/01-a-document.png img/livedocs/02-out-of-date.png
//go:embed img/telemetry/overview.png img/telemetry/background.png
//go:embed img/workbench/evidence-needed.png
//go:embed img/workbench/ontology-map.png img/workbench/sample-tour.png img/workbench/source-drawer.png
var Files embed.FS
