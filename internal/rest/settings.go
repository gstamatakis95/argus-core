// The namespace's settings over REST: GET and PUT /ui/settings (the stored record), GET /ui/settings/effective
// (every layer resolved, with the request's overrides on top and the layer each field came from) and
// GET /ui/settings/history. GET /ui/guidance and PUT /ui/guidance/{part} are the part of them that people write in
// their own words, and POST /ui/guidance/{part}/preview shows the prompts that they go into. Bodies
// are the protojson of argus.settings.v1.

package rest

import (
	"encoding/json"
	"net/http"

	"github.com/gstamatakis95/argus-knowledge-base/ports/access"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	settingsv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/settings/v1"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
)

// settingsRoutes registers the settings routes.
func (g *API) settingsRoutes() {
	g.handle("GET /ui/settings", access.WorkspaceRead, g.getSettings)
	g.handle("PUT /ui/settings", access.SettingsManage, g.putSettings)
	g.handle("GET /ui/settings/effective", access.WorkspaceRead, g.effectiveSettings)
	g.handle("GET /ui/guidance", access.WorkspaceRead, g.getGuidance)
	g.handle("POST /ui/guidance/{part}/preview", access.WorkspaceRead, g.previewGuidance)
	g.handle("PUT /ui/guidance/{part}", access.SettingsManage, g.setGuidance)
	g.handle("GET /ui/settings/history", access.WorkspaceRead, g.settingsHistory)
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
func (g *API) getSettings(c *call) (any, error) {
	r, err := g.d.Settings.Get(c.ctx, connect.NewRequest(&settingsv1.GetRequest{}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// putSettings answers PUT /ui/settings: {"settings": {...}, "merge": true} saves a new version.
func (g *API) putSettings(c *call) (any, error) {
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
	r, err := g.d.Settings.Put(c.ctx, connect.NewRequest(&settingsv1.PutRequest{Settings: st, Merge: in.Merge,
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: c.actor()}}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// effectiveSettings answers GET /ui/settings/effective with the request's overrides on top.
func (g *API) effectiveSettings(c *call) (any, error) {
	r, err := g.d.Settings.Effective(c.ctx, connect.NewRequest(&settingsv1.EffectiveRequest{
		Overrides: kset.OverridesOf(c.ctx)}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// settingsHistory answers GET /ui/settings/history.
func (g *API) settingsHistory(c *call) (any, error) {
	n, err := c.qint("limit", 20)
	if err != nil {
		return nil, err
	}
	r, err := g.d.Settings.History(c.ctx, connect.NewRequest(&settingsv1.HistoryRequest{Limit: int32(n)}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// getGuidance answers GET /ui/guidance: every part of the work that people can guide, with its standard text and what
// each layer says.
func (g *API) getGuidance(c *call) (any, error) {
	r, err := g.d.Settings.GetGuidance(c.ctx, connect.NewRequest(&settingsv1.GetGuidanceRequest{}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// previewGuidance answers POST /ui/guidance/{part}/preview: what a model is sent for the steps that read the part. With
// {"text": "...", "replace": false} it is as if that text was saved, and nothing is.
func (g *API) previewGuidance(c *call) (any, error) {
	var in struct {
		Text    *string `json:"text"`
		Replace bool    `json:"replace"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	req := &settingsv1.PreviewGuidanceRequest{Part: c.path("part")}
	if in.Text != nil || in.Replace {
		req.Guide = &settingsv1.Guide{Text: in.Text, Replace: &in.Replace}
	}
	r, err := g.d.Settings.PreviewGuidance(c.ctx, connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}

// setGuidance answers PUT /ui/guidance/{part}: {"text": "...", "replace": false} saves what the namespace says about
// the part, and an empty text takes it back.
func (g *API) setGuidance(c *call) (any, error) {
	var in struct {
		Text    string `json:"text"`
		Replace bool   `json:"replace"`
	}
	if err := c.decode(&in); err != nil {
		return nil, err
	}
	r, err := g.d.Settings.SetGuidance(c.ctx, connect.NewRequest(&settingsv1.SetGuidanceRequest{Part: c.path("part"),
		Guide:  &settingsv1.Guide{Text: &in.Text, Replace: &in.Replace},
		Author: &commonv1.Author{Kind: commonv1.AuthorKind_AUTHOR_KIND_HUMAN, Id: c.actor()}}))
	if err != nil {
		return nil, err
	}
	return protoAnswer(r.Msg)
}
