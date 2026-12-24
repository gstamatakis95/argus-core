// Datadog's browser monitoring in the workbench: only with an application id and a client token, which are
// public by design. Typed input is masked, page text stays visible.

package workbench

import (
	"bytes"
	"cmp"
	"encoding/json"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
)

// rumSDK is where the browser SDK is loaded from.
const rumSDK = "https://www.datadoghq-browser-agent.com/eu1/v7/datadog-rum.js"

// RUM says where the monitoring goes: the rum part of argus.yaml.
type RUM = config.RUM

// Monitored adds the monitoring script to the head of the workbench page, for whoever serves it: core itself, or a host
// that serves the files from elsewhere. The API is same-origin, so its traces join the session. The service is always
// argus-web, since DD_SERVICE is the name of the program that serves the page.
func Monitored(page []byte, version string, r RUM) []byte {
	if r.ApplicationID == "" || r.ClientToken == "" {
		return page
	}
	cfg, err := json.Marshal(map[string]any{"applicationId": r.ApplicationID, "clientToken": r.ClientToken,
		"site": cmp.Or(r.Site, "datadoghq.eu"), "service": "argus-web",
		"env": cmp.Or(r.Env, "dev"), "version": version, "sessionSampleRate": 100,
		"sessionReplaySampleRate": 100, "trackUserInteractions": true,
		"trackResources": true, "trackLongTasks": true, "defaultPrivacyLevel": "mask-user-input"})
	if err != nil {
		return page
	}
	tag := `<script src="` + rumSDK + `"></script><script>(function(c){c.allowedTracingUrls=[location.origin];` +
		`window.DD_RUM && window.DD_RUM.init(c);})(` + string(cfg) + `);</script></head>`
	return bytes.Replace(page, []byte("</head>"), []byte(tag), 1)
}
