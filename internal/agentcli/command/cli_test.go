package command

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

func TestAgentWaitTimeoutKeepsOriginalJobID(t *testing.T) {
	data, err := agentWaitTarget(context.Background(), filepath.Join(t.TempDir(), "config.json"), desktopclient.AgentTarget{}, "012345abcdef", time.Millisecond)
	if err == nil || data != nil || !strings.Contains(err.Error(), "job may still be running") {
		t.Fatal(string(data), err)
	}
}

func TestTargetVirtualization(t *testing.T) {
	if got := targetVirtualizationNote("selected"); got["status"] != "unknown" || got["next_action"] != "host.inspect" {
		t.Fatalf("remote target reported as checked: %+v", got)
	}
	if got := targetVirtualizationNote("client"); got["status"] != "not_applicable" {
		t.Fatalf("client target: %+v", got)
	}
}
