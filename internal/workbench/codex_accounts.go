package workbench

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

//go:embed codex_switch_core.py
var codexSwitchCoreScript string

var codexSwitchCoreDigest = func() string {
	sum := sha256.Sum256([]byte(codexSwitchCoreScript))
	return hex.EncodeToString(sum[:])
}()

const (
	codexAppPluginName = "codex-app"
	codexAppID         = "codex"
)

type codexAccountsState struct {
	mu                sync.Mutex
	syncMu            sync.Mutex
	syncedDigest      string
	wrapperSynced     bool
	autoSwitchKnown   bool
	autoSwitchEnabled bool
	wakeCh            chan struct{}
	notifyMu          sync.Mutex
	lastNotifiedAt    map[string]time.Time
	lastCheckAt       time.Time
}

var errCodexEnvBusy = errors.New("环境正在执行维护作业，请等待完成后重试")

func (c *codexAccountsState) ResetSyncCache() {
	c.mu.Lock()
	c.syncedDigest = ""
	c.wrapperSynced = false
	c.autoSwitchKnown = false
	c.autoSwitchEnabled = false
	c.mu.Unlock()
}

func (c *codexAccountsState) wakeChan() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wakeCh == nil {
		c.wakeCh = make(chan struct{}, 1)
	}
	return c.wakeCh
}

func (c *codexAccountsState) wake() {
	c.mu.Lock()
	if c.wakeCh == nil {
		c.wakeCh = make(chan struct{}, 1)
	}
	ch := c.wakeCh
	c.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (c *codexAccountsState) noteAutoSwitchEnabled(enabled bool) {
	c.mu.Lock()
	prevKnown := c.autoSwitchKnown
	prevEnabled := c.autoSwitchEnabled
	c.autoSwitchKnown = true
	c.autoSwitchEnabled = enabled
	c.mu.Unlock()
	if enabled && (!prevKnown || !prevEnabled) {
		c.wake()
	}
}

func (c *codexAccountsState) shouldPollAutoSwitch() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.autoSwitchKnown || c.autoSwitchEnabled
}

func (s *Server) noteCodexAutoSwitchFromPayload(payload json.RawMessage) {
	if len(payload) == 0 {
		return
	}
	var env struct {
		Settings *struct {
			AutoSwitch *struct {
				Enabled *bool `json:"enabled"`
			} `json:"auto_switch"`
		} `json:"settings"`
	}
	if json.Unmarshal(payload, &env) == nil && env.Settings != nil && env.Settings.AutoSwitch != nil && env.Settings.AutoSwitch.Enabled != nil {
		s.codexAccounts.noteAutoSwitchEnabled(*env.Settings.AutoSwitch.Enabled)
	}
}

func (s *Server) codexWriteContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(s.lifetimeContext(), timeout)
}

func setCodexRunningInPayload(payload json.RawMessage, running bool) json.RawMessage {
	var obj map[string]any
	if json.Unmarshal(payload, &obj) != nil || obj == nil {
		return payload
	}
	codexObj, ok := obj["codex"].(map[string]any)
	if !ok || codexObj == nil {
		codexObj = map[string]any{}
		obj["codex"] = codexObj
	}
	codexObj["running"] = running
	updated, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return updated
}

func (s *Server) codexDesktopTarget() (desktopAppTarget, bool) {
	return s.desktopAppTarget(codexAppPluginName, codexAppID)
}

const codexCLIWrapperScript = `target=""
if [ -x /usr/lib/chatgpt/resources/codex ]; then
  target="/usr/lib/chatgpt/resources/codex"
elif [ -x /usr/bin/codex ]; then
  target="/usr/bin/codex"
fi
if [ -z "$target" ]; then
  printf 'CODEX_WRAP=ABSENT\n'
else
  desired="$(printf '#!/bin/sh\nexec %s "$@"\n' "$target")"
  needs_write=0
  if [ ! -e /usr/local/bin/codex ]; then
    needs_write=1
  elif [ -f /usr/local/bin/codex ] && [ ! -L /usr/local/bin/codex ]; then
    current="$(cat /usr/local/bin/codex 2>/dev/null || true)"
    if grep -q '^#!/bin/sh$' /usr/local/bin/codex 2>/dev/null && grep -qE '^exec (/usr/lib/chatgpt/resources/codex|/usr/bin/codex) "\$@"$' /usr/local/bin/codex 2>/dev/null && [ "$current" != "$desired" ]; then
      needs_write=1
    fi
  fi
  if [ "$needs_write" = "1" ]; then
    sudo mkdir -p /usr/local/bin
    tmp_wrap="$(sudo mktemp /usr/local/bin/.codex-wrap.XXXXXX)"
    if printf '%s\n' "$desired" | sudo tee "$tmp_wrap" >/dev/null && sudo chmod 0755 "$tmp_wrap" && sudo mv -f "$tmp_wrap" /usr/local/bin/codex; then
      printf 'CODEX_WRAP=READY\n'
    else
      sudo rm -f "$tmp_wrap" >/dev/null 2>&1 || true
      exit 1
    fi
  else
    printf 'CODEX_WRAP=READY\n'
  fi
fi`

func (s *Server) ensureCodexCLIWrapper(ctx context.Context, force bool) error {
	s.codexAccounts.syncMu.Lock()
	defer s.codexAccounts.syncMu.Unlock()
	return s.ensureCodexCLIWrapperLocked(ctx, force)
}

func (s *Server) ensureCodexCLIWrapperLocked(ctx context.Context, force bool) error {
	if !force {
		s.codexAccounts.mu.Lock()
		done := s.codexAccounts.wrapperSynced
		s.codexAccounts.mu.Unlock()
		if done {
			return nil
		}
	}
	wrapCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := s.guestQuick(wrapCtx, codexCLIWrapperScript)
	if err != nil {
		return fmt.Errorf("同步 Codex CLI 包装脚本失败: %w", err)
	}
	text := string(out)
	s.codexAccounts.mu.Lock()
	s.codexAccounts.wrapperSynced = strings.Contains(text, "CODEX_WRAP=READY") || strings.Contains(text, "CODEX_WRAP=ABSENT")
	s.codexAccounts.mu.Unlock()
	return nil
}

// ensureCodexSwitchCore keeps ~/.local/bin/codex-switch in sync with the
// embedded engine and ensures /usr/local/bin/codex wraps the official desktop
// binary when present (zero extra disk copy, zero symlinks).
func (s *Server) ensureCodexSwitchCore(ctx context.Context) error {
	s.codexAccounts.mu.Lock()
	digestSynced := s.codexAccounts.syncedDigest == codexSwitchCoreDigest
	wrapperSynced := s.codexAccounts.wrapperSynced
	s.codexAccounts.mu.Unlock()

	if digestSynced && wrapperSynced {
		return nil
	}

	s.codexAccounts.syncMu.Lock()
	defer s.codexAccounts.syncMu.Unlock()

	s.codexAccounts.mu.Lock()
	digestSynced = s.codexAccounts.syncedDigest == codexSwitchCoreDigest
	wrapperSynced = s.codexAccounts.wrapperSynced
	s.codexAccounts.mu.Unlock()
	if digestSynced && wrapperSynced {
		return nil
	}

	if !digestSynced {
		probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := s.guestQuick(probeCtx, `p="$HOME/.local/bin/codex-switch"; if [ -x "$p" ]; then sha256sum "$p" | awk '{print $1}'; else printf 'MISSING'; fi`)
		cancel()
		if err == nil && strings.TrimSpace(string(out)) == codexSwitchCoreDigest {
			digestSynced = true
		}
	}

	if !digestSynced {
		installCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		installScript := `set -euo pipefail
mkdir -p "$HOME/.local/bin"
tmp="$(mktemp "$HOME/.local/bin/.codex-switch.XXXXXX")"
cat > "$tmp"
chmod 0755 "$tmp"
mv -f "$tmp" "$HOME/.local/bin/codex-switch"
`
		if !wrapperSynced {
			installScript += codexCLIWrapperScript
		}
		cmd := s.sshCommand(installCtx, "-T", s.sshTarget(), "--", "exec /bin/bash -c "+shellescape.Quote(installScript))
		cmd.Stdin = strings.NewReader(codexSwitchCoreScript)
		var outBuf bytes.Buffer
		cmd.Stdout, cmd.Stderr = &outBuf, &outBuf
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("部署 Codex 账号管理核心脚本失败: %v (%s)", err, strings.TrimSpace(outBuf.String()))
		}
		outText := outBuf.String()
		s.codexAccounts.mu.Lock()
		s.codexAccounts.syncedDigest = codexSwitchCoreDigest
		if !wrapperSynced && (strings.Contains(outText, "CODEX_WRAP=READY") || strings.Contains(outText, "CODEX_WRAP=ABSENT")) {
			s.codexAccounts.wrapperSynced = true
		}
		s.codexAccounts.mu.Unlock()
		return nil
	}

	s.codexAccounts.mu.Lock()
	s.codexAccounts.syncedDigest = codexSwitchCoreDigest
	s.codexAccounts.mu.Unlock()
	if !wrapperSynced {
		return s.ensureCodexCLIWrapperLocked(ctx, false)
	}
	return nil
}

func parseCodexJSONOutput(raw []byte) (json.RawMessage, string) {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return nil, ""
	}
	if json.Valid([]byte(text)) {
		return json.RawMessage(text), ""
	}
	idx := strings.LastIndex(text, "\n{")
	if idx >= 0 {
		candidate := strings.TrimSpace(text[idx+1:])
		if json.Valid([]byte(candidate)) {
			return json.RawMessage(candidate), ""
		}
	}
	if first := strings.IndexByte(text, '{'); first >= 0 {
		candidate := strings.TrimSpace(text[first:])
		if json.Valid([]byte(candidate)) {
			return json.RawMessage(candidate), ""
		}
	}
	return nil, text
}

func extractCodexError(payload json.RawMessage, fallback string) string {
	if len(payload) > 0 {
		var envelope struct {
			OK    *bool  `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal(payload, &envelope) == nil && strings.TrimSpace(envelope.Error) != "" {
			return strings.TrimSpace(envelope.Error)
		}
	}
	fallback = strings.TrimSpace(fallback)
	if runes := []rune(fallback); len(runes) > 360 {
		fallback = string(runes[:360])
	}
	if fallback != "" {
		return fallback
	}
	return "Codex 账号管理操作失败"
}

func (s *Server) runCodexSwitch(ctx context.Context, timeout time.Duration, args ...string) (json.RawMessage, error) {
	if !s.localVMStorage() {
		return nil, errors.New("当前环境暂不支持 Codex 账号管理")
	}
	if !s.vmRunning() {
		return nil, errors.New("请先启动 Codex Cage 环境")
	}
	if err := s.ensureCodexSwitchCore(ctx); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	quoted := make([]string, 0, len(args)+2)
	quoted = append(quoted, `"$HOME/.local/bin/codex-switch"`, "--json")
	for _, arg := range args {
		quoted = append(quoted, shellescape.Quote(arg))
	}
	cmd := s.sshCommand(runCtx, "-T", s.sshTarget(), "--", "exec "+strings.Join(quoted, " "))
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	payload, extra := parseCodexJSONOutput(stdout.Bytes())
	if err != nil {
		return nil, errors.New(extractCodexError(payload, stderr.String()+"\n"+extra))
	}
	if len(payload) == 0 {
		return nil, errors.New(extractCodexError(nil, stderr.String()+"\n"+extra))
	}
	var envelope struct {
		OK    *bool  `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(payload, &envelope) == nil && envelope.OK != nil && !*envelope.OK {
		return nil, errors.New(extractCodexError(payload, stderr.String()))
	}
	s.noteCodexAutoSwitchFromPayload(payload)
	return payload, nil
}

func (s *Server) codexDesktopRunning(ctx context.Context) (desktopAppTarget, bool, bool, error) {
	target, ok := s.codexDesktopTarget()
	if !ok {
		return desktopAppTarget{}, false, false, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	b, err := s.guestQuick(probeCtx, fmt.Sprintf(desktopAppSnapshot, target.id))
	if err != nil {
		return target, false, false, fmt.Errorf("探测 Codex 桌面应用状态失败：%w", err)
	}
	var st desktopAppState
	if err := json.Unmarshal(b, &st); err != nil {
		return target, false, false, fmt.Errorf("解析 Codex 桌面应用状态失败：%w", err)
	}
	if st.ID != "" && st.ID != target.id {
		return target, false, false, errors.New("Codex 桌面应用状态响应 ID 不匹配")
	}
	return target, st.Installed, st.Running, nil
}

func (s *Server) stopCodexDesktopSync(ctx context.Context) (wasRunning bool, err error) {
	target, installed, running, err := s.codexDesktopRunning(ctx)
	if err != nil {
		return false, err
	}
	if !installed {
		return false, nil
	}
	if s.desktopAppOps.cancelAndWait(target.id) {
		_, installed, running, err = s.codexDesktopRunning(ctx)
		if err != nil {
			return false, err
		}
		if !installed {
			return false, nil
		}
	}
	if !running {
		return false, nil
	}
	if err := s.runDesktopAppSession(ctx, target, "stop"); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Server) startCodexDesktopSync(ctx context.Context) (bool, error) {
	target, installed, running, err := s.codexDesktopRunning(ctx)
	if err != nil {
		return false, err
	}
	if !installed {
		return false, nil
	}
	if running {
		return true, nil
	}
	s.desktopAppOps.cancelAndWait(target.id)
	if err := s.runDesktopAppSession(ctx, target, "start"); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Server) codexAccountsStatus(w http.ResponseWriter, r *http.Request) {
	payload, err := s.runCodexSwitch(r.Context(), 35*time.Second, "list")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsRefreshQuota(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Selector string `json:"selector"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	args := []string{"limits"}
	if sel := strings.TrimSpace(input.Selector); sel != "" {
		if strings.HasPrefix(sel, "-") {
			http.Error(w, "账号标识无效", http.StatusBadRequest)
			return
		}
		args = append(args, sel)
	}
	payload, err := s.runCodexSwitch(r.Context(), 90*time.Second, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsCreate(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name       string `json:"name"`
		Note       string `json:"note"`
		CopyPrefs  *bool  `json:"copy_prefs"`
		CopySkills *bool  `json:"copy_skills"`
		SwitchNow  bool   `json:"switch_now"`
		RestartApp *bool  `json:"restart_app"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		http.Error(w, "请输入账号名称", http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(name, "-") {
		http.Error(w, "账号名称不能以 - 开头", http.StatusBadRequest)
		return
	}
	args := []string{"new", name}
	if note := strings.TrimSpace(input.Note); note != "" {
		args = append(args, "--note="+note)
	}
	if input.CopyPrefs != nil && !*input.CopyPrefs {
		args = append(args, "--no-copy-prefs")
	}
	if input.CopySkills != nil && !*input.CopySkills {
		args = append(args, "--no-copy-skills")
	}
	if input.SwitchNow {
		args = append(args, "--switch")
	}

	opCtx := r.Context()
	if input.SwitchNow {
		var cancel context.CancelFunc
		opCtx, cancel = s.codexWriteContext(150 * time.Second)
		defer cancel()
	}

	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	if input.SwitchNow && s.busy() {
		http.Error(w, errCodexEnvBusy.Error(), http.StatusConflict)
		return
	}

	wasRunning := false
	if input.SwitchNow {
		var err error
		if wasRunning, err = s.stopCodexDesktopSync(opCtx); err != nil {
			http.Error(w, "关闭 Codex 桌面应用失败："+err.Error(), http.StatusBadGateway)
			return
		}
	}

	payload, err := s.runCodexSwitch(opCtx, 60*time.Second, args...)
	if err != nil {
		if wasRunning {
			recoverCtx, recoverCancel := context.WithTimeout(s.lifetimeContext(), 40*time.Second)
			_, _ = s.startCodexDesktopSync(recoverCtx)
			recoverCancel()
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	wantRestart := input.SwitchNow && (input.RestartApp == nil || *input.RestartApp)
	if wantRestart {
		if started, startErr := s.startCodexDesktopSync(opCtx); startErr != nil {
			diagnostics.Log("warn", "codex-accounts", "restart codex after create failed: "+startErr.Error())
		} else if started {
			payload = setCodexRunningInPayload(payload, true)
		}
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsSwitch(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Selector   string `json:"selector"`
		RestartApp *bool  `json:"restart_app"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	sel := strings.TrimSpace(input.Selector)
	if sel == "" {
		http.Error(w, "请选择目标账号", http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(sel, "-") {
		http.Error(w, "账号标识无效", http.StatusBadRequest)
		return
	}
	wantRestart := input.RestartApp == nil || *input.RestartApp
	opCtx, cancel := s.codexWriteContext(180 * time.Second)
	defer cancel()
	payload, err := s.performCodexSwitch(opCtx, sel, wantRestart, "")
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errCodexEnvBusy) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsSwitchBest(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RestartApp *bool `json:"restart_app"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	wantRestart := input.RestartApp == nil || *input.RestartApp
	opCtx, cancel := s.codexWriteContext(180 * time.Second)
	defer cancel()
	payload, err := s.performCodexSwitch(opCtx, "__best__", wantRestart, "")
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errCodexEnvBusy) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) performCodexSwitch(ctx context.Context, selector string, wantRestart bool, expectActive string) (json.RawMessage, error) {
	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	if s.busy() {
		return nil, errCodexEnvBusy
	}

	wasRunning, err := s.stopCodexDesktopSync(ctx)
	if err != nil {
		return nil, fmt.Errorf("关闭 Codex 桌面应用失败：%w", err)
	}

	var args []string
	if selector == "__best__" {
		args = []string{"next"}
	} else {
		args = []string{"use", selector}
		if expectActive != "" {
			args = append(args, "--expect-active", expectActive)
		}
	}
	payload, err := s.runCodexSwitch(ctx, 90*time.Second, args...)
	if err != nil {
		if wasRunning {
			recoverCtx, recoverCancel := context.WithTimeout(s.lifetimeContext(), 40*time.Second)
			_, _ = s.startCodexDesktopSync(recoverCtx)
			recoverCancel()
		}
		return nil, err
	}

	var switched struct {
		Skipped  bool `json:"skipped"`
		Settings struct {
			AutoUpdateOnSwitch bool `json:"auto_update_on_switch"`
		} `json:"settings"`
		AppVersion struct {
			UpdateAvailable bool   `json:"update_available"`
			Candidate       string `json:"candidate"`
		} `json:"app_version"`
	}
	if json.Unmarshal(payload, &switched) == nil && switched.Skipped {
		if wasRunning {
			recoverCtx, recoverCancel := context.WithTimeout(s.lifetimeContext(), 40*time.Second)
			_, _ = s.startCodexDesktopSync(recoverCtx)
			recoverCancel()
		}
		return payload, nil
	}
	if switched.Settings.AutoUpdateOnSwitch && switched.AppVersion.UpdateAvailable {
		noticeKey := "update:" + switched.AppVersion.Candidate
		if s.shouldEmitCodexNotice(noticeKey, 30*time.Minute) {
			s.notifications.publish(notificationEvent{
				ID:            "codex-update-" + randomToken()[:12],
				Kind:          "codex_update_available",
				TerminalTitle: "发现 Codex 新版本 " + switched.AppVersion.Candidate,
				WorkspaceName: "请在 Codex 账号管理顶部点击更新按钮完成官方源升级",
			})
		}
	}

	if wantRestart {
		if started, startErr := s.startCodexDesktopSync(ctx); startErr != nil {
			diagnostics.Log("warn", "codex-accounts", "start codex after switch failed: "+startErr.Error())
		} else if started {
			payload = setCodexRunningInPayload(payload, true)
		}
	}
	return payload, nil
}

func (s *Server) codexAccountsUpdate(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Selector string  `json:"selector"`
		Name     *string `json:"name"`
		Note     *string `json:"note"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	sel := strings.TrimSpace(input.Selector)
	if sel == "" {
		http.Error(w, "缺少账号标识", http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(sel, "-") {
		http.Error(w, "账号标识无效", http.StatusBadRequest)
		return
	}
	args := []string{"rename", sel}
	if input.Name != nil && strings.TrimSpace(*input.Name) != "" {
		newName := strings.TrimSpace(*input.Name)
		if strings.HasPrefix(newName, "-") {
			http.Error(w, "账号名称不能以 - 开头", http.StatusBadRequest)
			return
		}
		args = append(args, newName)
	}
	if input.Note != nil {
		args = append(args, "--note="+*input.Note)
	}
	payload, err := s.runCodexSwitch(r.Context(), 30*time.Second, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || strings.HasPrefix(id, "-") {
		http.Error(w, "缺少有效的账号 ID", http.StatusBadRequest)
		return
	}
	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	payload, err := s.runCodexSwitch(r.Context(), 45*time.Second, "delete", id, "--yes")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsSettings(w http.ResponseWriter, r *http.Request) {
	var input struct {
		DataMode           string `json:"data_mode"`
		AutoPruneOnSwitch  *bool  `json:"auto_prune_on_switch"`
		AutoUpdateOnSwitch *bool  `json:"auto_update_on_switch"`
		AutoSwitch         *struct {
			Enabled     *bool  `json:"enabled"`
			Threshold5h *int   `json:"threshold_5h"`
			Threshold7d *int   `json:"threshold_7d"`
			IntervalSec *int   `json:"interval_sec"`
			Policy      string `json:"policy"`
			NotifyOnly  *bool  `json:"notify_only"`
		} `json:"auto_switch"`
		PoolSelector string `json:"pool_selector"`
		AutoPool     *bool  `json:"auto_pool"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	sel := strings.TrimSpace(input.PoolSelector)
	if strings.HasPrefix(sel, "-") {
		http.Error(w, "账号标识无效", http.StatusBadRequest)
		return
	}
	hasOtherSettings := input.DataMode != "" || input.AutoPruneOnSwitch != nil || input.AutoUpdateOnSwitch != nil || input.AutoSwitch != nil
	if sel != "" && input.AutoPool != nil {
		val := "off"
		if *input.AutoPool {
			val = "on"
		}
		payload, err := s.runCodexSwitch(r.Context(), 30*time.Second, "set-pool", sel, val)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !hasOtherSettings {
			writeRawJSON(w, payload)
			return
		}
	}

	args := []string{"settings"}
	boolFlag := func(v bool) string {
		if v {
			return "on"
		}
		return "off"
	}
	if input.DataMode != "" {
		args = append(args, "--data-mode", input.DataMode)
	}
	if input.AutoPruneOnSwitch != nil {
		args = append(args, "--auto-prune", boolFlag(*input.AutoPruneOnSwitch))
	}
	if input.AutoUpdateOnSwitch != nil {
		args = append(args, "--auto-update", boolFlag(*input.AutoUpdateOnSwitch))
	}
	if input.AutoSwitch != nil {
		if input.AutoSwitch.Enabled != nil {
			args = append(args, "--auto-switch", boolFlag(*input.AutoSwitch.Enabled))
		}
		if input.AutoSwitch.Threshold5h != nil {
			args = append(args, "--threshold-5h", strconv.Itoa(*input.AutoSwitch.Threshold5h))
		}
		if input.AutoSwitch.Threshold7d != nil {
			args = append(args, "--threshold-7d", strconv.Itoa(*input.AutoSwitch.Threshold7d))
		}
		if input.AutoSwitch.IntervalSec != nil {
			args = append(args, "--interval", strconv.Itoa(*input.AutoSwitch.IntervalSec))
		}
		if input.AutoSwitch.Policy != "" {
			args = append(args, "--policy", input.AutoSwitch.Policy)
		}
		if input.AutoSwitch.NotifyOnly != nil {
			args = append(args, "--notify-only", boolFlag(*input.AutoSwitch.NotifyOnly))
		}
	}
	payload, err := s.runCodexSwitch(r.Context(), 30*time.Second, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsMergeShared(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RestartApp *bool `json:"restart_app"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	opCtx, cancel := s.codexWriteContext(210 * time.Second)
	defer cancel()

	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	if s.busy() {
		http.Error(w, errCodexEnvBusy.Error(), http.StatusConflict)
		return
	}

	wasRunning, err := s.stopCodexDesktopSync(opCtx)
	if err != nil {
		http.Error(w, "关闭 Codex 桌面应用失败："+err.Error(), http.StatusBadGateway)
		return
	}
	payload, err := s.runCodexSwitch(opCtx, 120*time.Second, "merge-shared")
	if err != nil {
		if wasRunning {
			recoverCtx, recoverCancel := context.WithTimeout(s.lifetimeContext(), 40*time.Second)
			_, _ = s.startCodexDesktopSync(recoverCtx)
			recoverCancel()
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	wantRestart := input.RestartApp == nil || *input.RestartApp
	if wantRestart && wasRunning {
		if started, startErr := s.startCodexDesktopSync(opCtx); startErr != nil {
			diagnostics.Log("warn", "codex-accounts", "restart codex after merge failed: "+startErr.Error())
		} else if started {
			payload = setCodexRunningInPayload(payload, true)
		}
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsPrune(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IncludeApt        bool `json:"include_apt"`
		IncludeUserCaches bool `json:"include_user_caches"`
		StopIfRunning     bool `json:"stop_if_running"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	opCtx, cancel := s.codexWriteContext(210 * time.Second)
	defer cancel()

	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	if input.StopIfRunning && s.busy() {
		http.Error(w, errCodexEnvBusy.Error(), http.StatusConflict)
		return
	}

	wasRunning := false
	if input.StopIfRunning {
		var err error
		if wasRunning, err = s.stopCodexDesktopSync(opCtx); err != nil {
			http.Error(w, "关闭 Codex 桌面应用失败："+err.Error(), http.StatusBadGateway)
			return
		}
	}
	args := []string{"prune"}
	if input.IncludeApt {
		args = append(args, "--apt")
	}
	if input.IncludeUserCaches {
		args = append(args, "--user-caches")
	}
	if input.StopIfRunning {
		args = append(args, "--stop")
	}
	payload, err := s.runCodexSwitch(opCtx, 120*time.Second, args...)
	if err != nil {
		if wasRunning {
			recoverCtx, recoverCancel := context.WithTimeout(s.lifetimeContext(), 40*time.Second)
			_, _ = s.startCodexDesktopSync(recoverCtx)
			recoverCancel()
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if wasRunning {
		if started, startErr := s.startCodexDesktopSync(opCtx); startErr != nil {
			diagnostics.Log("warn", "codex-accounts", "restart codex after prune failed: "+startErr.Error())
		} else if started {
			payload = setCodexRunningInPayload(payload, true)
		}
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsAppVersion(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RefreshApt bool `json:"refresh_apt"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	args := []string{"app-version", "--with-status"}
	if input.RefreshApt {
		args = append(args, "--refresh")
	}
	payload, err := s.runCodexSwitch(r.Context(), 60*time.Second, args...)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeRawJSON(w, payload)
}

func (s *Server) codexAccountsAppUpdate(w http.ResponseWriter, r *http.Request) {
	var input struct{}
	if !readJSON(w, r, &input) {
		return
	}
	target, ok := s.codexDesktopTarget()
	if !ok {
		http.Error(w, "内置 Codex 应用配置未就绪", http.StatusNotFound)
		return
	}
	if !s.localVMStorage() {
		http.Error(w, "此环境暂不支持 Codex 应用更新", http.StatusNotImplemented)
		return
	}
	if !s.vmRunning() {
		http.Error(w, "请先启动 Codex Cage 环境", http.StatusConflict)
		return
	}
	s.launchRequestWithTarget(w, r, "desktop-app-update", desktopAppTargetKey(target), func() error {
		s.codexSwitchMu.Lock()
		s.codexSwitchMu.Unlock()
		if err := s.changeDesktopApp(target, "update"); err != nil {
			return err
		}
		_ = s.ensureCodexSwitchCore(s.operationContext())
		return nil
	})
}

func (s *Server) codexAccountsStopApp(w http.ResponseWriter, r *http.Request) {
	var input struct{}
	if !readJSON(w, r, &input) {
		return
	}
	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	wasRunning, err := s.stopCodexDesktopSync(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	jsonReply(w, map[string]any{"ok": true, "was_running": wasRunning})
}

func (s *Server) codexAccountsStartApp(w http.ResponseWriter, r *http.Request) {
	var input struct{}
	if !readJSON(w, r, &input) {
		return
	}
	s.codexSwitchMu.Lock()
	defer s.codexSwitchMu.Unlock()
	if _, err := s.startCodexDesktopSync(r.Context()); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	jsonReply(w, map[string]any{"ok": true})
}

func writeRawJSON(w http.ResponseWriter, payload json.RawMessage) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(payload)
}

func (s *Server) shouldEmitCodexNotice(key string, cooldown time.Duration) bool {
	s.codexAccounts.notifyMu.Lock()
	defer s.codexAccounts.notifyMu.Unlock()
	if s.codexAccounts.lastNotifiedAt == nil {
		s.codexAccounts.lastNotifiedAt = map[string]time.Time{}
	}
	now := time.Now()
	expire := max(cooldown, time.Hour)
	for k, ts := range s.codexAccounts.lastNotifiedAt {
		if now.Sub(ts) >= expire {
			delete(s.codexAccounts.lastNotifiedAt, k)
		}
	}
	if prev, ok := s.codexAccounts.lastNotifiedAt[key]; ok && now.Sub(prev) < cooldown {
		return false
	}
	s.codexAccounts.lastNotifiedAt[key] = now
	return true
}

// monitorCodexAutoSwitch periodically checks whether the active Codex account
// crossed configured 5h/7d thresholds and automatically rotates to the best
// eligible pool account without interrupting an active generation.
func (s *Server) monitorCodexAutoSwitch(ctx context.Context) {
	if s.desktopEntry || s.clientOnly {
		return
	}
	wake := s.codexAccounts.wakeChan()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			if s.codexAccounts.shouldPollAutoSwitch() {
				s.pollCodexAutoSwitchOnce(ctx)
			}
		case <-ticker.C:
			if s.codexAccounts.shouldPollAutoSwitch() {
				s.pollCodexAutoSwitchOnce(ctx)
			}
		}
	}
}

func (s *Server) pollCodexAutoSwitchOnce(ctx context.Context) {
	if !s.localVMStorage() || !s.vmRunning() || s.busy() {
		return
	}
	s.mu.Lock()
	ready := s.ready
	closing := s.closing
	s.mu.Unlock()
	if !ready || closing {
		return
	}
	if !s.codexSwitchMu.TryLock() {
		return
	}
	s.codexSwitchMu.Unlock()
	if _, ok := s.account.access(); !ok {
		return
	}
	payload, err := s.runCodexSwitch(ctx, 25*time.Second, "check-auto")
	if err != nil {
		return
	}
	var check struct {
		Enabled      bool   `json:"enabled"`
		ShouldSwitch bool   `json:"should_switch"`
		Deferred     bool   `json:"deferred"`
		NotifyOnly   bool   `json:"notify_only"`
		TargetID     string `json:"target_id"`
		TargetName   string `json:"target_name"`
		Reason       string `json:"reason"`
		IntervalSec  int    `json:"interval_sec"`
		ActiveID     string `json:"active_id"`
	}
	if json.Unmarshal(payload, &check) != nil {
		return
	}
	s.codexAccounts.noteAutoSwitchEnabled(check.Enabled)
	if !check.Enabled {
		return
	}
	minInterval := time.Duration(check.IntervalSec) * time.Second
	if minInterval < 30*time.Second {
		minInterval = 30 * time.Second
	}
	s.codexAccounts.mu.Lock()
	due := time.Since(s.codexAccounts.lastCheckAt) >= minInterval
	if due {
		s.codexAccounts.lastCheckAt = time.Now()
	}
	s.codexAccounts.mu.Unlock()

	if !check.ShouldSwitch && due {
		if livePayload, lErr := s.runCodexSwitch(ctx, 45*time.Second, "check-auto", "--refresh-live"); lErr == nil {
			_ = json.Unmarshal(livePayload, &check)
			s.codexAccounts.noteAutoSwitchEnabled(check.Enabled)
			if !check.Enabled {
				return
			}
		}
	}
	if !check.ShouldSwitch || check.Deferred || check.TargetID == "" {
		return
	}
	if check.NotifyOnly {
		noticeKey := "alert:" + check.ActiveID + ":" + check.TargetID
		if s.shouldEmitCodexNotice(noticeKey, 10*time.Minute) {
			s.notifications.publish(notificationEvent{
				ID:            "codex-alert-" + randomToken()[:12],
				Kind:          "codex_quota_alert",
				TerminalTitle: check.TargetName,
				WorkspaceName: check.Reason,
			})
		}
		return
	}
	swPayload, swErr := s.performCodexSwitch(ctx, check.TargetID, true, check.ActiveID)
	if swErr != nil {
		diagnostics.Log("warn", "codex-accounts", "auto-switch failed: "+swErr.Error())
		return
	}
	var outcome struct {
		Skipped bool `json:"skipped"`
	}
	if json.Unmarshal(swPayload, &outcome) == nil && outcome.Skipped {
		return
	}
	s.notifications.publish(notificationEvent{
		ID:            "codex-switched-" + randomToken()[:12],
		Kind:          "codex_auto_switch",
		TerminalTitle: check.TargetName,
		WorkspaceName: check.Reason,
	})
}
