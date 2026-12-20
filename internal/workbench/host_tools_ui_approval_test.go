package workbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

func TestHostApprovalPrefersUIAndFallsBackToNative(t *testing.T) {
	var broker desktopclient.UIApprovalBroker
	broker.Grace = 60 * time.Millisecond
	defer broker.Close()

	var nativeAsked atomic.Int32
	approvals := desktopclient.NewHostApprovals()
	approvals.AllowAnyDir = true
	approvals.UIAsk = broker.Ask
	approvals.Ask = func(context.Context, string, string) (desktop.Scope, bool) {
		nativeAsked.Add(1)
		return desktop.Once, true
	}

	req := hostbridge.CommandRequest{Command: "wc -c", Stdin: "sample input", Env: map[string]string{"LANG": "fr_FR.UTF-8"}, TimeoutSeconds: 45, Background: true, Dir: "/p/game", Project: "/p/game", Shell: "zsh"}

	// Without any UI subscriber, falls back immediately to the native dialog.
	if err := approvals.Approve(context.Background(), req); err != nil {
		t.Fatalf("fallback approve failed: %v", err)
	}
	if nativeAsked.Load() != 1 {
		t.Fatalf("expected 1 native fallback, got %d", nativeAsked.Load())
	}

	// With a UI subscriber attached, the prompt goes to UI and never touches native ask.
	events, unsub := broker.Subscribe()
	defer unsub()

	done := make(chan error, 1)
	go func() {
		done <- approvals.Approve(context.Background(), req)
	}()

	select {
	case ev := <-events:
		if ev.Kind != "request" || ev.Request == nil {
			t.Fatalf("unexpected event: %+v", ev)
		}
		if ev.Request.Kind != "command" || ev.Request.Target != "local" || ev.Request.Command != req.Command || ev.Request.Stdin != req.Stdin || ev.Request.ProjectGrant || !slices.Equal(ev.Request.Permissions, desktopclient.HostCommandsPermissions) || ev.Request.Dir != req.Dir || ev.Request.Shell != "zsh" || ev.Request.ProjectName != "game" {
			t.Fatalf("unexpected request payload: %+v", ev.Request)
		}
		var options struct {
			Env            map[string]string `json:"env"`
			Background     bool              `json:"background"`
			TimeoutSeconds int               `json:"timeout_seconds"`
		}
		if err := json.Unmarshal([]byte(ev.Request.Options), &options); err != nil || !options.Background || options.TimeoutSeconds != 45 || options.Env["LANG"] != "fr_FR.UTF-8" {
			t.Fatalf("unexpected command options: %q (%v)", ev.Request.Options, err)
		}
		if err := broker.Respond(ev.Request.ID, desktop.Once); err != nil {
			t.Fatalf("respond failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for UI approval request")
	}

	if err := <-done; err != nil {
		t.Fatalf("UI approve failed: %v", err)
	}
	if nativeAsked.Load() != 1 {
		t.Fatalf("native dialog should not have been called when UI answered: %d", nativeAsked.Load())
	}
}

func TestUIApprovalBrokerForceAskRejectsAlways(t *testing.T) {
	var broker desktopclient.UIApprovalBroker
	defer broker.Close()

	approvals := desktopclient.NewHostApprovals()
	approvals.UIAsk = broker.Ask
	approvals.Ask = func(context.Context, string, string) (desktop.Scope, bool) {
		t.Error("unexpected native fallback")
		return desktop.Deny, false
	}
	approvals.NeverAlways["use-cage/workspace_manage_extension"] = true

	events, unsub := broker.Subscribe()
	defer unsub()

	done := make(chan error, 1)
	go func() {
		done <- approvals.ApproveTool(context.Background(), hostbridge.ToolRequest{
			Plugin:    "use-cage",
			Tool:      "workspace_manage_extension",
			Arguments: `{"action":"reload"}`,
		})
	}()

	var id string
	select {
	case ev := <-events:
		if ev.Kind != "request" || ev.Request == nil || !ev.Request.ForceAsk {
			t.Fatalf("expected ForceAsk request, got %+v", ev)
		}
		id = ev.Request.ID
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ForceAsk request")
	}

	if err := broker.Respond(id, desktop.Always); err != desktopclient.ErrApprovalAlwaysNotAllowed {
		t.Fatalf("expected errApprovalAlwaysNotAllowed, got %v", err)
	}
	if err := broker.Respond(id, desktop.Once); err != nil {
		t.Fatalf("expected once to succeed after always rejected: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("approveTool failed: %v", err)
	}
}

func TestUIApprovalBrokerReconnectReplaysAndDisconnectFallsBack(t *testing.T) {
	var broker desktopclient.UIApprovalBroker
	broker.Grace = 120 * time.Millisecond
	defer broker.Close()

	// 1. Reconnect within grace period replays active prompt and succeeds.
	events1, unsub1 := broker.Subscribe()
	resultCh := make(chan approvalReply, 1)
	go func() {
		scope, ok := broker.Ask(context.Background(), desktopclient.UIApprovalRequest{Kind: "command", Target: "local", Command: "echo hi"})
		resultCh <- approvalReply{scope: scope, answered: ok}
	}()
	ev1 := <-events1
	if ev1.Kind != "request" || ev1.Request == nil {
		t.Fatalf("expected initial request, got %+v", ev1)
	}
	unsub1()

	time.Sleep(30 * time.Millisecond)
	events2, unsub2 := broker.Subscribe()
	defer unsub2()
	ev2 := <-events2
	if ev2.Kind != "request" || ev2.Request == nil || ev2.Request.ID != ev1.Request.ID {
		t.Fatalf("expected replayed request %s, got %+v", ev1.Request.ID, ev2)
	}
	if err := broker.Respond(ev2.Request.ID, desktop.Once); err != nil {
		t.Fatal(err)
	}
	got := <-resultCh
	if !got.answered || got.scope != desktop.Once {
		t.Fatalf("unexpected reply after reconnect: %+v", got)
	}
	unsub2()

	// 2. Permanent disconnect falls back (answered=false) after grace period.
	events3, unsub3 := broker.Subscribe()
	go func() {
		scope, ok := broker.Ask(context.Background(), desktopclient.UIApprovalRequest{Kind: "command", Target: "local", Command: "echo bye"})
		resultCh <- approvalReply{scope: scope, answered: ok}
	}()
	<-events3
	_, unsub4 := broker.Subscribe()
	unsub3()
	unsub4()

	select {
	case got := <-resultCh:
		if got.answered || got.scope != desktop.Deny {
			t.Fatalf("expected disconnect fallback (Deny, false), got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for disconnect fallback")
	}
}

func TestUIApprovalBrokerTimeoutResolvesWithoutFallback(t *testing.T) {
	var broker desktopclient.UIApprovalBroker
	defer broker.Close()

	events, unsub := broker.Subscribe()
	defer unsub()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	scope, answered := broker.Ask(ctx, desktopclient.UIApprovalRequest{Kind: "command", Target: "local", Command: "sleep 1"})
	if !answered || scope != desktop.Deny {
		t.Fatalf("expected timeout to return (Deny, true), got (%v, %v)", scope, answered)
	}
	ev1 := <-events
	ev2 := <-events
	if ev1.Kind != "request" || ev2.Kind != "resolved" || ev2.Resolved == nil || ev2.Resolved.Reason != "expired" {
		t.Fatalf("expected request then expired resolved, got %+v then %+v", ev1, ev2)
	}
}

func TestHostApprovalHTTPEndpointsRequireTrustedView(t *testing.T) {
	s := &Server{
		token:   "test-token-12345678901234567890123456789012",
		session: "test-session",
		origin:  "http://localhost:12345",
	}
	defer s.clientState.UIApprovals.Close()

	// Untrusted request to SSE endpoint must be forbidden.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/host-tools/approvals/events", nil)
	s.endpoint().HostApprovalEvents(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted SSE status = %d, want 403", rec.Code)
	}

	// Untrusted respond must be forbidden.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/host-tools/approvals/abc", bytes.NewBufferString(`{"scope":"once"}`))
	req.SetPathValue("id", "abc")
	s.endpoint().HostApprovalRespond(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted respond status = %d, want 403", rec.Code)
	}

	// The host agent channel holds the trusted cookie too; it must not see or
	// answer a prompt.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(method, "/api/client/approvals/abc", bytes.NewBufferString(`{"scope":"once"}`))
		req.SetPathValue("id", "abc")
		req.AddCookie(&http.Cookie{Name: s.cookieName() + "-desktop", Value: desktopclient.TrustedViewProof(s.token)})
		req.Header.Set(desktopclient.JobInitiatorHeader, desktopclient.JobInitiatorAgent)
		if method == http.MethodGet {
			s.endpoint().HostApprovalEvents(rec, req)
		} else {
			s.endpoint().HostApprovalRespond(rec, req)
		}
		if rec.Code != http.StatusForbidden {
			t.Fatalf("agent %s status = %d, want 403", method, rec.Code)
		}
	}

	// Trusted SSE + HTTP respond round-trip.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/client/approvals/events", s.endpoint().HostApprovalEvents)
	mux.HandleFunc("POST /api/client/approvals/{id}", s.endpoint().HostApprovalRespond)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()
	sseReq, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/client/approvals/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: s.cookieName() + "-desktop", Value: desktopclient.TrustedViewProof(s.token)}
	sseReq.AddCookie(cookie)

	resp, err := ts.Client().Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": connected") {
		t.Fatalf("expected connected comment, got %q (%v)", line, err)
	}
	_, _ = reader.ReadString('\n') // blank line

	replyCh := make(chan approvalReply, 1)
	go func() {
		scope, ok := s.clientState.UIApprovals.Ask(context.Background(), desktopclient.UIApprovalRequest{
			Kind:        "tool",
			Target:      "remote_to_local",
			HostName:    "build-box",
			Plugin:      "unity",
			Tool:        "run_tests",
			Arguments:   `{"mode":"EditMode"}`,
			Permissions: []string{"commands"},
		})
		replyCh <- approvalReply{scope: scope, answered: ok}
	}()

	var eventName, dataLine string
	for {
		l, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatalf("reading SSE event: %v", readErr)
		}
		l = strings.TrimSpace(l)
		if l == "" && dataLine != "" {
			break
		}
		if v, ok := strings.CutPrefix(l, "event: "); ok {
			eventName = v
		}
		if v, ok := strings.CutPrefix(l, "data: "); ok {
			dataLine = v
		}
	}
	if eventName != "request" {
		t.Fatalf("event = %q, want request", eventName)
	}
	var gotReq desktopclient.UIApprovalRequest
	if err := json.Unmarshal([]byte(dataLine), &gotReq); err != nil {
		t.Fatalf("unmarshal SSE payload: %v", err)
	}
	if gotReq.ID == "" || gotReq.Plugin != "unity" || gotReq.Target != "remote_to_local" || gotReq.HostName != "build-box" {
		t.Fatalf("unexpected SSE payload: %+v", gotReq)
	}

	postReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/client/approvals/"+gotReq.ID, bytes.NewBufferString(`{"scope":"always"}`))
	if err != nil {
		t.Fatal(err)
	}
	postReq.Header.Set("Content-Type", "application/json")
	postReq.AddCookie(cookie)
	postResp, err := ts.Client().Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("respond status = %d, want 200", postResp.StatusCode)
	}

	got := <-replyCh
	if !got.answered || got.scope != desktop.Always {
		t.Fatalf("got reply %+v, want (Always, true)", got)
	}
}

func TestHostFileApprovalUsesUIModalAndRemembersGrant(t *testing.T) {
	a := desktopclient.NewHostApprovals()
	a.AllowAnyDir = true
	var gotReq desktopclient.UIApprovalRequest
	uiCalls, nativeCalls := 0, 0
	a.UIAsk = func(_ context.Context, req desktopclient.UIApprovalRequest) (desktop.Scope, bool) {
		uiCalls++
		gotReq = req
		return desktop.Always, true
	}
	a.Ask = func(context.Context, string, string) (desktop.Scope, bool) {
		nativeCalls++
		return desktop.Deny, true
	}

	req := hostbridge.FileRequest{
		Tool:    "write_local_file",
		Path:    "/tmp/example.txt",
		Summary: "write /tmp/example.txt (12 bytes)",
		Bytes:   12,
		Write:   true,
	}
	if err := a.ApproveFile(context.Background(), req); err != nil {
		t.Fatalf("first approveFile: %v", err)
	}
	if uiCalls != 1 || nativeCalls != 0 {
		t.Fatalf("calls: ui=%d native=%d, want 1/0", uiCalls, nativeCalls)
	}
	if gotReq.Kind != "tool" || gotReq.Target != "local" || gotReq.Plugin != desktopclient.HostCommandsPlugin || gotReq.Tool != "write_local_file" {
		t.Fatalf("unexpected UI approval request: %+v", gotReq)
	}
	// Second call should reuse the computer-wide always grant without prompting again.
	if err := a.ApproveFile(context.Background(), req); err != nil {
		t.Fatalf("second approveFile: %v", err)
	}
	if uiCalls != 1 || nativeCalls != 0 {
		t.Fatalf("second call prompted again: ui=%d native=%d", uiCalls, nativeCalls)
	}
}
