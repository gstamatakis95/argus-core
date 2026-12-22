// The Confluence Cloud connector (REST v2): the pages of a space, newest change first, each stored as a document
// whose upstream version number travels in its metadata. Links are followed only on the site the caller named, so
// the credentials never go to another host.

package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/ingest/parse"
)

// Confluence is one space of a Confluence Cloud site.
type Confluence struct {
	BaseURL  string
	Email    string
	APIToken string
	SpaceID  string
	HTTP     *http.Client
}

// confluenceVersion is the version of a page.
type confluenceVersion struct {
	Number    any    `json:"number"`
	CreatedAt string `json:"createdAt"`
}

// confluencePage is a page, with its body when it was asked for.
type confluencePage struct {
	ID       string            `json:"id"`
	Title    *string           `json:"title"`
	SpaceID  any               `json:"spaceId"`
	ParentID any               `json:"parentId"`
	Version  confluenceVersion `json:"version"`
	Body     struct {
		Storage struct {
			Value string `json:"value"`
		} `json:"storage"`
	} `json:"body"`
}

// get reads one JSON answer of the site.
func (c Confluence) get(ctx context.Context, path string, out any) error {
	base, err := url.Parse(strings.TrimRight(c.BaseURL, "/"))
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return invalid("base_url is not a web address")
	}
	u, err := base.Parse(path)
	if err != nil || u.Host != base.Host || u.Scheme != base.Scheme {
		return invalid("confluence linked to another site")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Email, c.APIToken)
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return invalid("cannot reach confluence: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return invalid("confluence answered %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("confluence: %w", err)
	}
	return nil
}

// Changed lists the ids of the pages changed after since (every page when empty), newest first.
func (c Confluence) Changed(ctx context.Context, since string) ([]string, error) {
	var refs []string
	next := "/wiki/api/v2/spaces/" + url.PathEscape(c.SpaceID) + "/pages?limit=100&sort=-modified-date"
	for next != "" {
		var list struct {
			Results []confluencePage `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := c.get(ctx, next, &list); err != nil {
			return nil, err
		}
		for _, p := range list.Results {
			if since != "" && p.Version.CreatedAt <= since {
				return refs, nil
			}
			refs = append(refs, p.ID)
		}
		next = list.Links.Next
	}
	return refs, nil
}

// Fetch reads one page.
func (c Confluence) Fetch(ctx context.Context, ref string) (parse.RawDoc, error) {
	var p confluencePage
	if err := c.get(ctx, "/wiki/api/v2/pages/"+url.PathEscape(ref)+"?body-format=storage", &p); err != nil {
		return parse.RawDoc{}, err
	}
	title := ref
	if p.Title != nil {
		title = *p.Title
	}
	day := p.Version.CreatedAt
	meta := map[string]any{"space_id": p.SpaceID, "upstream_version": p.Version.Number,
		"date": day[:min(10, len(day))], "parent_id": p.ParentID}
	return parse.Content(ctx, p.Body.Storage.Value, "confluence_storage", "confluence:"+ref, title, meta)
}

// SyncConfluence stores the pages of a space changed after since and returns the document ids.
func (g *Ingest) SyncConfluence(ctx context.Context, c Confluence, since string) ([]string, error) {
	refs, err := c.Changed(ctx, since)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		raw, err := c.Fetch(ctx, ref)
		if err != nil {
			return nil, err
		}
		id, err := g.Ingest(ctx, raw)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}
