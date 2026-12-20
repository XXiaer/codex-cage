package desktopclient

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

func TestClientRequiresWindowForEveryRemotePluginUse(t *testing.T) {
	p := t.TempDir()
	g := NewGateway(p)
	defer g.Close()
	g.ClientOnly = true
	var broker UIApprovalBroker
	defer broker.Close()
	g.UIApprovalAsk = broker.Ask
	// Never open a system prompt in this test.
	g.approvalAsk = func(context.Context, string, string) (desktop.Scope, bool) {
		t.Error("unexpected non-window fallback")
		return desktop.Deny, true
	}
	m := hostbridge.Manifest{Name: "calendar", Permissions: []string{"network"}}
	// An old grant must not silently authorize the selected server.
	grants := &HostGrants{Path: filepath.Join(p, "host-grants.json")}
	if err := grants.Grant(hostGrantRemotePlugin+m.Name, m.Permissions); err != nil {
		t.Fatal(err)
	}
	svc := g.ensureRemotePluginServices(&remotehost.Session{Context: t.Context()}, "remote", p)
	ask := svc.bridge.localApprove(m)
	req := hostbridge.ToolRequest{Plugin: m.Name, Tool: "read", Arguments: "{}"}
	if err := ask(t.Context(), req); err == nil {
		t.Fatal("request without a window was approved")
	}
	events, unsubscribe := broker.Subscribe()
	defer unsubscribe()
	verify := func(scope desktop.Scope) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- ask(t.Context(), req) }()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		answered := false
		for {
			select {
			case e := <-events:
				if e.Request == nil {
					continue
				}
				if !e.Request.ForceAsk || e.Request.Plugin != m.Name || e.Request.HostName != "remote" {
					t.Fatalf("unexpected prompt: %+v", e.Request)
				}
				if err := broker.Respond(e.Request.ID, desktop.Always); !errors.Is(err, ErrApprovalAlwaysNotAllowed) {
					t.Fatalf("permanent grant accepted: %v", err)
				}
				if err := broker.Respond(e.Request.ID, scope); err != nil {
					t.Fatal(err)
				}
				answered = true
			case err := <-done:
				if !answered || (err == nil) != (scope == desktop.Once) {
					t.Fatalf("requested %v, got %v", scope, err)
				}
				return
			case <-timer.C:
				t.Fatal("window received no approval request")
			}
		}
	}
	verify(desktop.Once)
	verify(desktop.Deny)
}
