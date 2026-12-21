// The namespace's settings over REST: GET and PUT /ui/settings (the stored record), GET /ui/settings/effective
// (every layer resolved, with the request's overrides on top and the layer each field came from) and
// GET /ui/settings/history. Bodies are the protojson of argus.settings.v1.

package gateway

import (
	"encoding/json"
	"net/http"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-core/gen/go/argus/settings/v1"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
)

// settingsRoutes registers the settings routes.
func (g *Gateway) settingsRoutes() {
	g.handle("GET /ui/settings", g.getSettings)
	g.handle("PUT /ui/settings", g.putSettings)
	g.handle("GET /ui/settings/effective", g.effectiveSettings)
	g.handle("GET /ui/settings/history", g.settingsHistory)
}

// protoAnswer writes a message as protojson.
func protoAnswer(m proto.Message) (any, error) {
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// getSettings answers GET /ui/settings.
func (g *Gateway) getSettings(c *call) (any, error) {
	r, err := g.D.Settings.Get(c.ctx, connect.NewRequest(&settingsv1.GetRequest{}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// putSettings answers PUT /ui/settings: {"settings": {...}, "merge": true} saves a new version.
func (g *Gateway) putSettings(c *call) (any, error) {
	var in struct {
		Settings json.RawMessage `json:"settings"`
		Merge    bool            `json:"merge"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	st := &settingsv1.Settings{}
	if len(in.Settings) > 0 {
		if err := protojson.Unmarshal(in.Settings, st); err != nil {
			return nil, status(http.StatusBadRequest, "settings: %v", err)
		}
	}
	r, err := g.D.Settings.Put(c.ctx, connect.NewRequest(&settingsv1.PutRequest{Settings: st, Merge: in.Merge,
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: c.actor()}}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// effectiveSettings answers GET /ui/settings/effective with the request's overrides on top.
func (g *Gateway) effectiveSettings(c *call) (any, error) {
	r, err := g.D.Settings.Effective(c.ctx, connect.NewRequest(&settingsv1.EffectiveRequest{
		Overrides: kset.OverridesOf(c.ctx)}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// settingsHistory answers GET /ui/settings/history.
func (g *Gateway) settingsHistory(c *call) (any, error) {
	n, err := c.qint("limit", 20)
	if err != nil {
		return nil, err
	}
	r, err := g.D.Settings.History(c.ctx, connect.NewRequest(&settingsv1.HistoryRequest{Limit: int32(n)}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}
