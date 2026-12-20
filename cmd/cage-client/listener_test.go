package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

// Exercise the real listener on a private profile. A subprocess keeps signal
// handlers and diagnostic streams out of the test runner.
func TestClientListener(t *testing.T) {
	if len(os.Args) > 1 && os.Args[len(os.Args)-1] == "--serve-test-client" {
		if err := run([]string{"serve"}); err != nil {
			t.Fatal(err)
		}
		return
	}
	profile := t.TempDir()
	config := filepath.Join(profile, "client-settings.json")
	// Simulate an explicit profile path shared with an offline full app.
	if err := diagnostics.New(profile).Record("info", "frontend", "workload only"); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(profile, "logs", "events-older.jsonl")
	if err := os.WriteFile(old, []byte("workload only"), 0600); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-90 * 24 * time.Hour)
	if err := os.Chtimes(old, expired, expired); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(profile, "control.log")
	if err := os.WriteFile(legacy, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClientListener$", "--", "--serve-test-client")
	cmd.Env = append(os.Environ(), host.ConfigEnv+"="+config)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- cmd.Wait(); close(stopped) }()
	defer func() { cancel(); <-stopped }()
	var client *desktopclient.Controller
	for {
		c, err := desktopclient.ConnectController(profile)
		if err == nil {
			client = c
			break
		}
		if !errors.Is(err, desktopclient.ErrControllerUnavailable) {
			t.Fatal(err)
		}
		select {
		case err := <-stopped:
			t.Fatalf("client exited before launch: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	defer client.Close()
	if !client.Launch.ClientOnly || client.Launch.DesktopGateway || !desktopclient.SameControllerConfig(config, client.Launch.ConfigPath) {
		t.Fatal("launcher did not bind the requested client profile")
	}
	entry, err := url.Parse(client.Launch.URL)
	if err != nil || entry.Fragment == "" {
		t.Fatal("missing launch ticket")
	}
	call := func(path string, input, output any, want int) {
		t.Helper()
		method := http.MethodGet
		if input != nil {
			method = http.MethodPost
		}
		code, err := client.Call(method, path, input, output)
		if err != nil || code != want {
			t.Fatalf("%s %s: got %d (%v), want %d", method, path, code, err, want)
		}
	}
	call("/api/client/context", nil, nil, http.StatusUnauthorized)
	ticket := map[string]string{"token": entry.Fragment}
	call("/api/session", ticket, nil, http.StatusOK)
	call("/api/session", ticket, nil, http.StatusUnauthorized)
	call("/api/diagnostics/events", map[string]string{"source": "frontend", "level": "info", "message": "test connection failed"}, nil, http.StatusOK)
	var current desktopclient.ClientContext
	call("/api/client/context", nil, &current, http.StatusOK)
	if !current.ClientOnly || current.DesktopGateway || current.Mode == "local" || current.ConnectionID == "local" {
		t.Error("client advertised a local workload")
	}
	call("/api/client/hosts", nil, nil, http.StatusOK)
	call("/api/client/local", struct{}{}, nil, http.StatusConflict)
	call("/api/remote/manifest", nil, nil, http.StatusNotFound)
	call("/api/host-cli", nil, nil, http.StatusForbidden)
	call("/api/desktop-local/status", struct{}{}, nil, http.StatusNotFound)
	call("/api/start", struct{}{}, nil, http.StatusConflict)
	// The same listener serves browser pages, agent calls and the local
	// native window. Only the last can receive and answer the user's prompts.
	approval := "/api/client/approvals/no-such-prompt"
	answer := map[string]string{"scope": "once"}
	call(approval, answer, nil, http.StatusForbidden)
	if e := clientAgent(t, config, 3, "request", "GET", "/api/client/approvals/events"); e["http_status"] != float64(http.StatusForbidden) {
		t.Fatalf("agent saw a window prompt: %v", e)
	}
	var remote desktopclient.LaunchResponse
	call("/api/launch", map[string]any{"token": client.Record.Token, "remote_desktop": true}, &remote, http.StatusOK)
	consume := func(raw string) {
		t.Helper()
		u, err := url.Parse(raw)
		if err != nil || u.Fragment == "" {
			t.Fatal("missing ticket")
		}
		call("/api/session", map[string]string{"token": u.Fragment}, nil, http.StatusOK)
	}
	consume(remote.URL)
	call(approval, answer, nil, http.StatusForbidden)
	t.Setenv("CAGE_DESKTOP_OWNER_PID", "1")
	if _, err := desktopclient.RemoteLauncher().Desktop(config, desktopclient.DesktopOptions{}); err == nil {
		t.Errorf("invalid window PID accepted")
	}
	t.Setenv("CAGE_DESKTOP_OWNER_PID", strconv.Itoa(os.Getpid()))
	native, err := desktopclient.RemoteLauncher().Desktop(config, desktopclient.DesktopOptions{})
	if err != nil {
		t.Fatal(err)
	}
	consume(native.URL)
	stream, err := client.HTTP.Get(client.Origin + "/api/client/approvals/events")
	if err != nil {
		t.Fatal(err)
	}
	stream.Body.Close()
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("native approval stream: %s", stream.Status)
	}
	call(approval, answer, nil, http.StatusNotFound)
	// Reusing the same cookie jar for a less privileged ticket must drop
	// the previous view's proof, in both directions.
	for _, remoteView := range []bool{false, true} {
		if remoteView {
			native, err = desktopclient.RemoteLauncher().Desktop(config, desktopclient.DesktopOptions{})
			if err != nil {
				t.Fatal(err)
			}
			consume(native.URL)
		}
		var next desktopclient.LaunchResponse
		call("/api/launch", map[string]any{"token": client.Record.Token, "remote_desktop": remoteView}, &next, http.StatusOK)
		consume(next.URL)
		code, err := client.Call(http.MethodPost, approval, answer, nil)
		if err != nil || code != http.StatusForbidden {
			t.Errorf("window proof survived ticket exchange (remote=%t): %d %v", remoteView, code, err)
		}
	}
	input := filepath.Join(profile, "missing-host.json")
	if err := os.WriteFile(input, []byte(`{"host_id":"missing","deploy":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	if e := clientAgent(t, config, 1, "call", "client.connect", "--input", input); e["http_status"] != float64(http.StatusBadRequest) {
		t.Errorf("connect did not reach host lookup: %v", e)
	}

	// Cancel while the SSH handshake is pending. A lightweight client has
	// neither a Linux server nor a local fallback after the connection is gone.
	pending, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Close()
	hostRecord := remotehost.HostProfile{Name: "pending", Host: "127.0.0.1", Port: pending.Addr().(*net.TCPAddr).Port, User: "test", Platform: "linux", Auth: remotehost.AuthConfig{Kind: "key_file", IdentityFile: filepath.Join(profile, "test-key")}}
	var saved remotehost.HostProfile
	call("/api/client/hosts", hostRecord, &saved, http.StatusOK)
	var connecting remotehost.ConnectionState
	body, err := json.Marshal(map[string]string{"host_id": saved.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, body, 0600); err != nil {
		t.Fatal(err)
	}
	reply := clientAgentReply(t, config, 0, "call", "client.connect", "--input", input)
	data := reply["data"].(map[string]any)
	if reply["status"] != "accepted" || data["state"] != "connecting" {
		t.Errorf("pending handshake reported as finished: %v", reply)
	}
	call("/api/client/connection", nil, &connecting, http.StatusOK)
	if connecting.ConnectionID == "" || connecting.ConnectionID != data["connection_id"] {
		t.Fatal("no pending SSH connection")
	}
	var disconnected desktopclient.ClientContext
	call("/api/client/disconnect", map[string]string{"connection_id": connecting.ConnectionID}, &disconnected, http.StatusOK)
	if disconnected.Mode != "none" || disconnected.ConnectionID != "" || disconnected.ServerPlatform != "" || disconnected.State.State != "disconnected" {
		t.Errorf("disconnected client still advertises a workload: %+v", disconnected)
	}
	call("/api/start", struct{}{}, nil, http.StatusConflict)

	if _, err = desktopclient.WorkloadLauncher(nil, nil, nil).PrepareUpdate(config, false); err == nil {
		t.Fatal("workload updater accepted the remote client's control record")
	}
	result, err := desktopclient.RemoteLauncher().PrepareUpdate(config, true)
	if err != nil || result.Status != "prepared" {
		t.Fatalf("client handoff failed: %s (%v)", result.Status, err)
	}
	if err = <-stopped; err != nil {
		t.Fatal(err)
	}
	checkOfflineDiagnostics(t, config)
	if b, err := os.ReadFile(old); err != nil || string(b) != "workload only" {
		t.Errorf("removed workload logs: %v", err)
	}
	if b, err := os.ReadFile(legacy); err != nil || string(b) != "preserve" {
		t.Errorf("client listener imported workload logs: %v", err)
	}
	for _, name := range []string{"control.json", filepath.Base(config), "state", "account.json"} {
		if _, err := os.Lstat(filepath.Join(profile, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected client file %s: %v", name, err)
		}
	}
}

func checkOfflineDiagnostics(t *testing.T, config string) {
	t.Helper()
	t.Setenv(host.ConfigEnv, config)
	defer diagnostics.SetDefault(diagnostics.Default())
	out := filepath.Join(t.TempDir(), "report.zip")
	for _, connection := range []string{"local", "gone"} {
		if run([]string{"diagnostics", "--json", "--connection", connection, out}) == nil {
			t.Errorf("accepted %q", connection)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("wrote bundle for unavailable %q", connection)
		}
	}
	if err := run([]string{"diagnostics", "--json", out}); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	found := false
	for _, f := range archive.File {
		if f.Name == "logs/events-older.jsonl" || strings.HasPrefix(f.Name, "desktop/") {
			t.Errorf("unexpected %s", f.Name)
		}
		if f.Name == "logs/events.jsonl" {
			content, err := fs.ReadFile(&archive.Reader, f.Name)
			if err != nil || bytes.Contains(content, []byte("workload only")) {
				t.Errorf("unexpected diagnostic content: %v", err)
			}
			found = bytes.Contains(content, []byte("test connection failed"))
		}
	}
	if !found {
		t.Error("missing offline client diagnostics")
	}

}
