package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/agentcli/command"
)

func clientAgent(t *testing.T, config string, want int, args ...string) map[string]any {
	t.Helper()
	reply := clientAgentReply(t, config, want, args...)
	if want != 0 {
		return reply["error"].(map[string]any)
	}
	return reply["data"].(map[string]any)
}

func clientAgentReply(t *testing.T, config string, want int, args ...string) map[string]any {
	t.Helper()
	var out bytes.Buffer
	code := command.ClientMain(append(args, "--config", config), strings.NewReader(""), &out)
	var reply map[string]any
	if json.Unmarshal(out.Bytes(), &reply) != nil || code != want {
		t.Fatalf("%v exited %d, want %d: %s", args, code, want, &out)
	}
	return reply
}

func TestClientAgentInitOnlyPreparesStorage(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "client")
	config := filepath.Join(profile, "config.json")
	for _, created := range []bool{true, false} {
		got := clientAgent(t, config, 0, "init")
		if got["created"] != created {
			t.Fatalf("init: %v", got)
		}
		if files, err := os.ReadDir(profile); err != nil || len(files) != 0 {
			t.Fatalf("client init must only create its directory: %v %v", files, err)
		}
	}
	// Client storage can contain data from an earlier installation. Do not
	// validate or repair it as a local workload configuration.
	if err := os.WriteFile(config, []byte("existing client data"), 0600); err != nil {
		t.Fatal(err)
	}
	clientAgent(t, config, 0, "init")
	if b, err := os.ReadFile(config); err != nil || string(b) != "existing client data" {
		t.Fatalf("profile overwritten: %v", err)
	}
}
func TestClientAgentDoesNotOperateLocalWorkload(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	if r := clientAgent(t, config, 0, "host.inspect"); r["status"] != "not_applicable" || r["code"] != "host_virtualization_not_applicable" || !strings.Contains(r["message"].(string), "远程主机") {
		t.Errorf("local hardware inspected: %v", r["status"])
	}
	for _, scope := range []string{"local", "desktop"} {
		if e := clientAgent(t, config, 2, "doctor", "--scope", scope); e["code"] != "invalid_input" {
			t.Errorf("scope %s: %v", scope, e)
		}
	}
	if e := clientAgent(t, config, 3, "service.start"); e["next_action"] != "open_desktop" {
		t.Errorf("service: %v", e)
	}
	if e := clientAgent(t, config, 2, "call", "status"); e["next_action"] != "client.context" {
		t.Errorf("unselected status: %v", e)
	}
}

func TestClientAgentAdvertisesListenerActions(t *testing.T) {
	config := filepath.Join(t.TempDir(), "client.json")
	data := clientAgent(t, config, 0, "capabilities")
	names := map[string]bool{}
	for _, row := range data["operations"].([]any) {
		op := row.(map[string]any)
		name := op["name"].(string)
		names[name] = true
		if strings.HasPrefix(name, "client.") && strings.Contains(op["description"].(string), "desktop scope") {
			t.Errorf("unsupported scope for %s", name)
		}
	}
	for _, name := range []string{"client.context", "client.connect", "client.disconnect", "client.hosts", "settings.get"} {
		if !names[name] {
			t.Errorf("missing %s", name)
		}
	}
	for _, name := range []string{"client.local-status", "client.local-stop", "client.candidate", "client.commit", "client.cancel", "client.trusted-login"} {
		if names[name] {
			t.Errorf("advertised unsupported %s", name)
		}
	}
}
