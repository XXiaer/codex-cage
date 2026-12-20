package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
)

func TestCodexAccountsDefaultsAndDigest(t *testing.T) {
	if got := claudeTerminalCommand(Preferences{}); got != "codex" {
		t.Fatalf("empty terminal command = %q, want codex", got)
	}
	if got := claudeTerminalCommand(Preferences{ClaudeTerminalCommand: "claude"}); got != "codex" {
		t.Fatalf("legacy default terminal command = %q, want codex", got)
	}
	if got := claudeTerminalCommand(Preferences{ClaudeTerminalCommand: "codex --model o3"}); got != "codex --model o3" {
		t.Fatalf("custom terminal command = %q, want codex --model o3", got)
	}

	if got := desktopAppInstance("codex-app", "codex"); got != "6f00924579d61bd1906bb521" {
		t.Fatalf("codex app instance ID changed to %q, must stay 6f00924579d61bd1906bb521 to preserve logins", got)
	}

	bundled, ok := hostbridge.DefaultPluginByName("codex-app")
	if !ok {
		t.Fatalf("codex-app must be bundled as a default plugin")
	}
	review, ok := reviewedDesktopApps["codex-app"]
	if !ok || !slices.Contains(review.digests, bundled.Digest) {
		t.Fatalf("bundled codex-app digest %q is not in reviewedDesktopApps", bundled.Digest)
	}
}

func TestCodexAccountsJSONParsingAndErrors(t *testing.T) {
	raw := []byte("warning line\n{\n  \"ok\": true,\n  \"count\": 4\n}\n")
	payload, extra := parseCodexJSONOutput(raw)
	if len(payload) == 0 || extra != "" {
		t.Fatalf("expected valid trailing JSON, got payload=%q extra=%q", payload, extra)
	}
	var parsed map[string]any
	if err := json.Unmarshal(payload, &parsed); err != nil {
		t.Fatalf("invalid parsed JSON: %v", err)
	}
	if parsed["count"] != float64(4) {
		t.Fatalf("count = %v, want 4", parsed["count"])
	}

	errMsg := extractCodexError(json.RawMessage(`{"ok":false,"error":"目标账号不存在"}`), "fallback")
	if errMsg != "目标账号不存在" {
		t.Fatalf("extractCodexError = %q, want 目标账号不存在", errMsg)
	}
	if got := extractCodexError(nil, "stderr failure"); got != "stderr failure" {
		t.Fatalf("extractCodexError fallback = %q", got)
	}
}

func TestCodexAccountsTerminalScriptAndWorktree(t *testing.T) {
	script := terminalScript("/workspace/demo", "codex", "codex", "term-1")
	if script == "" || !bytes.Contains([]byte(script), []byte("TERMINAL_COMMAND=codex")) {
		t.Fatalf("unexpected codex terminal script: %q", script)
	}
	name := "feat-ui"
	var req terminalRequest
	req.Kind = "codex"
	req.Worktree = &name
	if err := normalizeTerminalWorktree(&req, "codex"); err != nil {
		t.Fatalf("normalizeTerminalWorktree(codex) failed: %v", err)
	}
}

func TestCodexCageAutoUpdateDisabled(t *testing.T) {
	u := appupdate.Updater{}
	cfg := filepath.Join(t.TempDir(), "config.json")
	st, err := u.Check(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Updater.Check returned error: %v", err)
	}
	if st.Phase != "current" {
		t.Fatalf("Updater.Check phase = %q, want current", st.Phase)
	}
	var buf bytes.Buffer
	if code := u.Run(cfg, []string{"check"}, &buf); code != 0 {
		t.Fatalf("Updater.Run exit = %d, want 0", code)
	}
	about := u.CheckAbout(context.Background(), cfg)
	if about.Source.Status != "current" || about.Release.Status != "current" {
		t.Fatalf("CheckAbout unexpected statuses: %+v", about)
	}
}

func TestCodexNotificationsAllowEmptyTerminalID(t *testing.T) {
	var hub notificationHub
	ch, unsub := hub.subscribe()
	defer unsub()

	if hub.publish(notificationEvent{ID: "non-codex-1", Kind: "turn_completed"}) {
		t.Fatal("non-codex notification without TerminalID should be rejected")
	}
	for _, kind := range []string{"codex_auto_switch", "codex_quota_alert", "codex_update_available"} {
		ev := notificationEvent{ID: "ev-" + kind, Kind: kind, TerminalTitle: "title", WorkspaceName: "detail"}
		if !hub.publish(ev) {
			t.Fatalf("codex notification %q without TerminalID should be published", kind)
		}
		select {
		case got := <-ch:
			if got.Kind != kind || got.ID != ev.ID {
				t.Fatalf("received %+v, want %+v", got, ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for %q", kind)
		}
	}
}

func TestCodexAccountsValidationAndErrorTruncation(t *testing.T) {
	// Rune-safe truncation for Chinese fallback errors.
	longChinese := strings.Repeat("切号失败原因测试", 60)
	got := extractCodexError(nil, longChinese)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 360 {
		t.Fatalf("extractCodexError utf8=%v runes=%d, want valid 360 runes", utf8.ValidString(got), utf8.RuneCountInString(got))
	}

	// setCodexRunningInPayload updates codex.running in place.
	updated := setCodexRunningInPayload(json.RawMessage(`{"ok":true,"codex":{"running":false,"app_id":"abc"}}`), true)
	var obj map[string]any
	if err := json.Unmarshal(updated, &obj); err != nil {
		t.Fatalf("unmarshal updated payload: %v", err)
	}
	codexMap, _ := obj["codex"].(map[string]any)
	if codexMap["running"] != true || codexMap["app_id"] != "abc" {
		t.Fatalf("unexpected codex map: %+v", codexMap)
	}

	// Parameter validation rejects leading '-' and runs BEFORE acquiring codexSwitchMu.
	s := testServer(t)
	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()

	for _, tc := range []struct {
		method, path, body string
	}{
		{"POST", "/api/codex-accounts/create", `{"name":"-bad","switch_now":true}`},
		{"POST", "/api/codex-accounts/refresh-quota", `{"selector":"-bad"}`},
		{"POST", "/api/codex-accounts/switch", `{"selector":"-bad"}`},
		{"POST", "/api/codex-accounts/settings", `{"pool_selector":"-bad","auto_pool":false}`},
		{"POST", "/api/codex-accounts/update", `{"selector":"-bad","name":"ok"}`},
		{"POST", "/api/codex-accounts/update", `{"selector":"acct-1","name":"-bad"}`},
		{"DELETE", "/api/codex-accounts/-bad", ``},
	} {
		w := request(s, tc.method, tc.path, s.origin, tc.body, true)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s %s %s -> status %d (%s), want 400", tc.method, tc.path, tc.body, w.Code, strings.TrimSpace(w.Body.String()))
		}
	}
}

func TestCodexAutoSwitchSleepWakeAndNoticePrune(t *testing.T) {
	s := testServer(t)
	if !s.codexAccounts.shouldPollAutoSwitch() {
		t.Fatal("initial unknown state should allow one probe")
	}
	s.codexAccounts.noteAutoSwitchEnabled(false)
	if s.codexAccounts.shouldPollAutoSwitch() {
		t.Fatal("disabled auto-switch should stop polling")
	}
	s.codexAccounts.noteAutoSwitchEnabled(true)
	if !s.codexAccounts.shouldPollAutoSwitch() {
		t.Fatal("enabled auto-switch should resume polling")
	}
	select {
	case <-s.codexAccounts.wakeChan():
	default:
		t.Fatal("enabling auto-switch should wake monitor loop")
	}
	s.codexAccounts.ResetSyncCache()
	if !s.codexAccounts.shouldPollAutoSwitch() {
		t.Fatal("ResetSyncCache should allow re-probing after restart")
	}

	s.codexAccounts.lastNotifiedAt = map[string]time.Time{
		"stale": time.Now().Add(-2 * time.Hour),
	}
	if !s.shouldEmitCodexNotice("fresh", 10*time.Minute) {
		t.Fatal("fresh notice should emit")
	}
	if _, exists := s.codexAccounts.lastNotifiedAt["stale"]; exists {
		t.Fatal("expired notice key should be purged")
	}
}

func TestCodexDeviceAuthURLAndTerminalActivity(t *testing.T) {
	for _, valid := range []string{
		"https://auth.openai.com/codex/device",
		"https://chatgpt.com/codex/device/",
		"https://auth.openai.com/oauth/authorize?state=1",
		"https://claude.com/cai/oauth/authorize/?x=1",
	} {
		if !claudeAuthorizationURL(valid) {
			t.Errorf("expected valid auth URL %q to be accepted", valid)
		}
	}
	for _, invalid := range []string{
		"http://auth.openai.com/codex/device",
		"https://example.org/codex/device",
		"https://auth.openai.com:8443/codex/device",
	} {
		if claudeAuthorizationURL(invalid) {
			t.Errorf("expected invalid auth URL %q to be rejected", invalid)
		}
	}

	session := newTerminalSession(nil)
	session.kind = "codex"
	ended, running := session.activityLocked()
	if ended || !running {
		t.Fatalf("running codex terminal activityLocked() = (%v, %v), want (false, true)", ended, running)
	}
	close(session.done)
}
