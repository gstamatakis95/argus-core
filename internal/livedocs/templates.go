// Descriptions to start a new document from, one JSON file each.

package livedocs

import (
	"embed"
	"io/fs"
	"path"
	"strings"
	"sync"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	pb "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1"
)

//go:embed templates/*.json
var templateFiles embed.FS

// readTemplates reads the files once, in the order of their names.
var readTemplates = sync.OnceValue(func() []*pb.Template {
	names, err := fs.Glob(templateFiles, "templates/*.json")
	if err != nil {
		panic(err)
	}
	out := make([]*pb.Template, len(names))
	for i, n := range names {
		b, err := templateFiles.ReadFile(n)
		if err != nil {
			panic(err)
		}
		out[i] = &pb.Template{}
		if err := protojson.Unmarshal(b, out[i]); err != nil {
			panic(n + ": " + err.Error())
		}
		out[i].Id = strings.TrimLeft(strings.TrimSuffix(path.Base(n), ".json"), "0123456789-")
	}
	return out
})

// templates are copies of the templates, for a caller to change.
func templates() []*pb.Template {
	var out []*pb.Template
	for _, t := range readTemplates() {
		out = append(out, proto.CloneOf(t))
	}
	return out
}
