// Tests of the browser monitoring snippet.

package workbench

import (
	"strings"
	"testing"
)

// TestBrowserMonitoringNeedsBothSettings checks the page is untouched until the two public ids are set.
func TestBrowserMonitoringNeedsBothSettings(t *testing.T) {
	page := []byte("<html><head><title>x</title></head><body></body></html>")
	r := RUM{ApplicationID: "app"}
	if got := string(Monitored(page, "1.0.0", r)); got != string(page) {
		t.Fatalf("half configured: %s", got)
	}
	r.ClientToken = "tok</script>"
	got := string(Monitored(page, "1.0.0", r))
	if !strings.Contains(got, rumSDK) || !strings.Contains(got, `"applicationId":"app"`) ||
		!strings.HasSuffix(got, "</script></head><body></body></html>") {
		t.Fatalf("configured: %s", got)
	}
	if strings.Contains(got, "tok</script>") {
		t.Fatal("a setting can end the script")
	}
}
