package cage

import (
	"strings"
	"testing"
)

func TestFirefoxProvisioningUsesOnlyFirefox(t *testing.T) {
	for _, script := range []string{DefaultConfig().SetupScript(), DefaultConfig().StartScript()} {
		for _, retired := range []string{"/usr/bin/chromium", "--remote-debugging-pipe", "--disable-blink-features", "/etc/chromium/policies/managed/command-line-warnings.json"} {
			if strings.Contains(script, retired) {
				t.Errorf("obsolete launcher in guest script: %s", retired)
			}
		}
		for _, required := range []string{"/usr/bin/firefox-esr", "/usr/local/lib/firefox.mjs", "ExecStartPre=+/usr/local/libexec/browser-ports"} {
			if !strings.Contains(script, required) {
				t.Errorf("missing Firefox dependency: %s", required)
			}
		}
	}
}
