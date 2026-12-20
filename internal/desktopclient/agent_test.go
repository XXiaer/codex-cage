package desktopclient

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func TestAgentRedactionPreservesOperationalValues(t *testing.T) {
	input := `{"id":"012345abcdef","clone_key":"` + strings.Repeat("a", 64) + `","workspace":"/Users/test/project","dns_url":"https://1.1.1.1/dns-query","error":"fetch https://secret.example/sub?token=very-secret failed","job":{"log":"password=hidden"}}`
	output := agentRedact(input)
	if !json.Valid([]byte(output)) || strings.Contains(output, "very-secret") || strings.Contains(output, "hidden") {
		t.Fatal(output)
	}
	for _, value := range []string{"012345abcdef", strings.Repeat("a", 64), "/Users/test/project", "https://1.1.1.1/dns-query"} {
		if !strings.Contains(output, value) {
			t.Fatal("operational field redacted", output)
		}
	}
}

func TestAgentRedactionOfRecoveryNames(t *testing.T) {
	const mixed = "请调用 proxy.edit-node 或 account.status. dial proxy.status.example:443 proxy.route:80 token=private"
	if got := diagnostics.RedactWithPublicNames(mixed, agentOperationNames()); got != "请调用 proxy.edit-node 或 account.status. dial [host] [host] token=[redacted]" {
		t.Errorf("operation names and private endpoints: %s", got)
	}
}

func TestAgentDNSCheckRoute(t *testing.T) {
	// Verify settings.dns_check is registered in agent operations.
	var found bool
	for _, op := range AgentOperations() {
		if op.Name == "settings.dns_check" && op.path == "/api/settings/dns-check" && op.method == "POST" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("settings.dns_check missing from AgentOperations")
	}
}
