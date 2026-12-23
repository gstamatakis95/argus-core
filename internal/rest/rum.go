// Datadog's browser monitoring in the workbench: only when ARGUS_RUM_APPLICATION_ID and ARGUS_RUM_CLIENT_TOKEN are
// set, which are public by design. Typed input is masked, page text stays visible.

package rest

import (
	"bytes"
	"encoding/json"
	"os"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
)

// rumSDK is where the browser SDK is loaded from.
const rumSDK = "https://www.datadoghq-browser-agent.com/eu1/v7/datadog-rum.js"

// withRUM adds the monitoring script to the page's head. The API is same-origin, so its traces join the session.
func withRUM(page []byte, version string) []byte {
	app, token := config.Get("RUM_APPLICATION_ID", ""), config.Get("RUM_CLIENT_TOKEN", "")
	if app == "" || token == "" {
		return page
	}
	cfg, err := json.Marshal(map[string]any{"applicationId": app, "clientToken": token,
		"site": config.Get("RUM_SITE", "datadoghq.eu"), "service": envOr("DD_SERVICE", "argus-web"),
		"env": envOr("DD_ENV", "dev"), "version": version, "sessionSampleRate": 100,
		"sessionReplaySampleRate": config.Int("RUM_REPLAY_RATE", 100), "trackUserInteractions": true,
		"trackResources": true, "trackLongTasks": true, "defaultPrivacyLevel": "mask-user-input"})
	if err != nil {
		return page
	}
	tag := `<script src="` + rumSDK + `"></script><script>(function(c){c.allowedTracingUrls=[location.origin];` +
		`window.DD_RUM && window.DD_RUM.init(c);})(` + string(cfg) + `);</script></head>`
	return bytes.Replace(page, []byte("</head>"), []byte(tag), 1)
}

// envOr reads a variable of the environment that is not a setting of Argus.
func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
