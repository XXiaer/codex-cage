package desktopclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

const (
	RemotePluginBridgeProtocol   = "cage-plugin-bridge-v1"
	RemotePluginBridgeFrameLimit = 4 << 20
	RemotePluginBridgePingEvery  = 20 * time.Second
	RemotePluginBridgeCallWait   = 3 * time.Minute
)

type BridgePluginSpec struct {
	Name        string      `json:"name"`
	DisplayName string      `json:"display_name,omitempty"`
	Tools       []*mcp.Tool `json:"tools"`
}

type BridgeFrame struct {
	Type      string                    `json:"type"`
	ID        string                    `json:"id,omitempty"`
	Plugins   []BridgePluginSpec        `json:"plugins,omitempty"`
	Accepted  []hostbridge.ToolInfo     `json:"accepted,omitempty"`
	Skipped   []hostbridge.ProxySkipped `json:"skipped,omitempty"`
	Tool      string                    `json:"tool,omitempty"`
	Arguments json.RawMessage           `json:"arguments,omitempty"`
	Result    *mcp.CallToolResult       `json:"result,omitempty"`
	Error     string                    `json:"error,omitempty"`
}

type clientBridgePluginItem struct {
	Name        string                    `json:"name"`
	DisplayName string                    `json:"display_name,omitempty"`
	Version     string                    `json:"version,omitempty"`
	Description string                    `json:"description,omitempty"`
	Permissions []string                  `json:"permissions"`
	Shared      bool                      `json:"shared"`
	Running     bool                      `json:"running"`
	Tools       []hostbridge.ToolInfo     `json:"tools,omitempty"`
	Skipped     []hostbridge.ProxySkipped `json:"skipped,omitempty"`
	Problem     string                    `json:"problem,omitempty"`
}

type clientBridgeStatus struct {
	Supported bool                     `json:"supported"`
	Connected bool                     `json:"connected"`
	Plugins   []clientBridgePluginItem `json:"plugins"`
	Error     string                   `json:"error,omitempty"`
}

type clientPluginBridgeManager struct {
	session    *remotehost.Session
	hostName   string
	profileDir string
	ask        func(context.Context, string, string) (desktop.Scope, bool)
	uiAsk      func(context.Context, UIApprovalRequest) (desktop.Scope, bool)
	grants     *HostGrants

	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	shared      map[string]bool
	running     map[string]*hostbridge.External
	problems    map[string]string
	accepted    map[string][]hostbridge.ToolInfo
	skipped     map[string][]hostbridge.ProxySkipped
	stream      io.ReadWriteCloser
	streamMu    sync.Mutex
	streamReady bool
	streamDone  chan struct{}
	streamErr   string
}

func NewClientPluginBridgeManager(session *remotehost.Session, hostName, profileDir string, ask func(context.Context, string, string) (desktop.Scope, bool)) *clientPluginBridgeManager {
	if ask == nil {
		ask = desktop.AskScope
	}
	ctx, cancel := context.WithCancel(session.Context)
	m := &clientPluginBridgeManager{
		session:    session,
		hostName:   hostName,
		profileDir: profileDir,
		ask:        ask,
		grants:     &HostGrants{Path: filepath.Join(profileDir, "host-grants.json")},
		ctx:        ctx,
		cancel:     cancel,
		shared:     map[string]bool{},
		running:    map[string]*hostbridge.External{},
		problems:   map[string]string{},
		accepted:   map[string][]hostbridge.ToolInfo{},
		skipped:    map[string][]hostbridge.ProxySkipped{},
	}
	context.AfterFunc(ctx, func() { m.closeAll() })
	return m
}

func (m *clientPluginBridgeManager) Close() {
	m.cancel()
	m.closeAll()
}

func (m *clientPluginBridgeManager) closeAll() {
	m.mu.Lock()
	stream := m.stream
	m.stream = nil
	m.streamReady = false
	done := m.streamDone
	m.streamDone = nil
	exts := make([]*hostbridge.External, 0, len(m.running))
	for name, ext := range m.running {
		exts = append(exts, ext)
		delete(m.running, name)
	}
	m.mu.Unlock()
	if stream != nil {
		_ = stream.Close()
	}
	if done != nil {
		<-done
	}
	for _, ext := range exts {
		ext.Close()
	}
}

func (m *clientPluginBridgeManager) pluginsDir() string {
	return filepath.Join(m.profileDir, "plugins")
}

func (m *clientPluginBridgeManager) readLocalSettings(name string) map[string]string {
	var all map[string]map[string]string
	data, err := os.ReadFile(filepath.Join(m.profileDir, "plugin-settings.json"))
	if err != nil {
		return nil
	}
	if json.Unmarshal(data, &all) != nil {
		return nil
	}
	return all[name]
}

func (m *clientPluginBridgeManager) pluginEnv(manifest hostbridge.Manifest) ([]string, error) {
	if manifest.Contributes == nil || len(manifest.Contributes.Settings) == 0 {
		return nil, nil
	}
	saved := m.readLocalSettings(manifest.Name)
	var env []string
	var missing []string
	for _, item := range manifest.Contributes.Settings {
		if item.Type == hostbridge.SettingSecret {
			if item.Required {
				return nil, errors.New("需要密钥设置的本机插件暂不支持反向共享给远程主机")
			}
			continue
		}
		val := strings.TrimSpace(saved[item.ID])
		if val == "" {
			val = item.Default
		}
		if val == "" {
			if item.Required {
				missing = append(missing, item.Title)
			}
			continue
		}
		if hostbridge.ValidSettingValue(val) {
			env = append(env, item.Env+"="+val)
		}
	}
	if len(missing) > 0 {
		return nil, &hostbridge.MissingSettingsError{Plugin: manifest.Name, Settings: missing}
	}
	return env, nil
}

func (m *clientPluginBridgeManager) localApprove(manifest hostbridge.Manifest) func(context.Context, hostbridge.ToolRequest) error {
	approvals := NewHostApprovals()
	approvals.Ask = m.ask
	approvals.UIAsk = m.uiAsk
	approvals.Grants = m.grants
	approvals.Permissions = map[string][]string{manifest.Name: manifest.Permissions}
	label := strings.TrimSpace(m.hostName)
	if label == "" {
		label = "远程主机"
	}
	return func(ctx context.Context, request hostbridge.ToolRequest) error {
		title := fmt.Sprintf("允许远程主机「%s」使用你这台电脑上的插件？", label)
		msg := "请求来源　远程主机「" + label + "」\n插件「" + request.Plugin + "」\n工具　" + request.Tool + "\n\n" + request.Arguments +
			"\n\n插件将以你的系统账户权限在当前这台电脑上运行。「始终允许」只记住远程主机对该插件的使用，可在插件页随时撤销。"
		uiReq := UIApprovalRequest{
			Kind:        "tool",
			Target:      "remote_to_local",
			HostName:    label,
			Plugin:      request.Plugin,
			Tool:        request.Tool,
			Arguments:   request.Arguments,
			Permissions: manifest.Permissions,
		}
		return approvals.decideWithRequest(ctx, hostGrantRemotePlugin+request.Plugin, manifest.Permissions, request.Arguments, len(request.Arguments), title, msg, RemoteApprovalPrompt{}, uiReq, false)
	}
}

func (m *clientPluginBridgeManager) SetShared(ctx context.Context, name string, shared bool) (clientBridgeStatus, error) {
	if !m.session.Manifest.Capabilities["client_plugin_bridge"] {
		return m.snapshot(), errors.New("此远程 Cage 尚不支持本机插件反向桥接")
	}
	if !hostbridge.ValidPluginName(name) {
		return m.snapshot(), errors.New("插件名称无效")
	}
	if !shared {
		m.mu.Lock()
		delete(m.shared, name)
		ext := m.running[name]
		delete(m.running, name)
		delete(m.problems, name)
		delete(m.accepted, name)
		delete(m.skipped, name)
		remaining := len(m.running)
		m.mu.Unlock()
		if ext != nil {
			ext.Close()
		}
		if remaining == 0 {
			m.closeStreamOnly()
		} else {
			_ = m.pushRegistration()
		}
		return m.snapshot(), nil
	}

	dir := filepath.Join(m.pluginsDir(), name)
	manifest, err := hostbridge.LoadManifest(dir)
	if err != nil || manifest.Name != name {
		return m.snapshot(), errors.New("本机没有找到这个插件")
	}
	if manifest.Kind != hostbridge.KindHost {
		return m.snapshot(), errors.New("只有本机插件需要反向桥接；环境内插件会自动同步到远程")
	}
	if !manifest.Supported() || manifest.Unavailable(version.Version, true) != "" {
		return m.snapshot(), errors.New("这个插件不支持当前本机系统或版本")
	}
	if len(manifest.ServerCommand()) == 0 {
		return m.snapshot(), errors.New("这个插件没有提供可供 Claude 调用的 MCP 工具")
	}
	if hostbridge.CommandUsesProjectDir(manifest.ServerCommand()) {
		return m.snapshot(), errors.New("依赖本机当前项目目录的插件暂不支持反向桥接")
	}

	m.mu.Lock()
	already := m.running[name]
	m.shared[name] = true
	delete(m.problems, name)
	m.mu.Unlock()

	if already == nil {
		ext := &hostbridge.External{
			Manifest: manifest,
			Dir:      dir,
			Approve:  m.localApprove(manifest),
			Env: func(context.Context) ([]string, error) {
				return m.pluginEnv(manifest)
			},
		}
		startCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		err := ext.Start(startCtx)
		cancel()
		if err != nil {
			ext.Close()
			m.mu.Lock()
			delete(m.shared, name)
			m.problems[name] = err.Error()
			m.mu.Unlock()
			return m.snapshot(), err
		}
		m.mu.Lock()
		if m.ctx.Err() != nil || !m.shared[name] {
			m.mu.Unlock()
			ext.Close()
			return m.snapshot(), errors.New("远程连接已变化")
		}
		m.running[name] = ext
		m.mu.Unlock()
	}

	if err := m.ensureStream(ctx); err != nil {
		m.mu.Lock()
		m.streamErr = err.Error()
		m.mu.Unlock()
		return m.snapshot(), err
	}
	if err := m.pushRegistration(); err != nil {
		return m.snapshot(), err
	}
	return m.snapshot(), nil
}

func (m *clientPluginBridgeManager) closeStreamOnly() {
	m.mu.Lock()
	stream := m.stream
	m.stream = nil
	m.streamReady = false
	done := m.streamDone
	m.streamDone = nil
	m.streamErr = ""
	m.mu.Unlock()
	if stream != nil {
		_ = stream.Close()
	}
	if done != nil {
		<-done
	}
}

func (m *clientPluginBridgeManager) ensureStream(ctx context.Context) error {
	m.mu.Lock()
	if m.stream != nil && m.streamReady {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.session.Origin+"/api/host-tools/client-bridge", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", RemotePluginBridgeProtocol)
	res, err := m.session.Transport.RoundTrip(req)
	if err != nil {
		return errors.New("无法建立本机插件反向通道")
	}
	stream, ok := res.Body.(io.ReadWriteCloser)
	if res.StatusCode != http.StatusSwitchingProtocols || !ok || !strings.EqualFold(res.Header.Get("Upgrade"), RemotePluginBridgeProtocol) {
		res.Body.Close()
		if res.StatusCode == http.StatusLocked {
			return errors.New("请先解锁远程 Cage 账户，再共享本机插件")
		}
		return fmt.Errorf("远程服务未接受反向桥接（HTTP %d）", res.StatusCode)
	}

	done := make(chan struct{})
	m.mu.Lock()
	if m.ctx.Err() != nil {
		m.mu.Unlock()
		_ = stream.Close()
		return errors.New("远程连接已断开")
	}
	oldStream := m.stream
	m.stream = stream
	m.streamReady = true
	m.streamDone = done
	m.streamErr = ""
	m.mu.Unlock()
	if oldStream != nil {
		_ = oldStream.Close()
	}

	go m.readLoop(stream, done)
	return nil
}

func (m *clientPluginBridgeManager) sendFrame(stream io.ReadWriteCloser, frame BridgeFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(data) > RemotePluginBridgeFrameLimit {
		return errors.New("bridge frame too large")
	}
	data = append(data, '\n')
	m.streamMu.Lock()
	defer m.streamMu.Unlock()
	_, err = stream.Write(data)
	return err
}

func (m *clientPluginBridgeManager) pushRegistration() error {
	m.mu.Lock()
	stream := m.stream
	specs := make([]BridgePluginSpec, 0, len(m.running))
	names := make([]string, 0, len(m.running))
	for name := range m.running {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ext := m.running[name]
		tools := ext.ModelTools()
		if len(tools) == 0 {
			continue
		}
		specs = append(specs, BridgePluginSpec{
			Name:        ext.Manifest.Name,
			DisplayName: ext.Manifest.DisplayName,
			Tools:       tools,
		})
	}
	m.mu.Unlock()
	if stream == nil {
		return errors.New("反向插件通道未连接")
	}
	return m.sendFrame(stream, BridgeFrame{Type: "register", Plugins: specs})
}

func (m *clientPluginBridgeManager) readLoop(stream io.ReadWriteCloser, done chan struct{}) {
	defer func() {
		_ = stream.Close()
		m.mu.Lock()
		if m.stream == stream {
			m.stream = nil
			m.streamReady = false
		}
		m.mu.Unlock()
		close(done)
	}()

	var cancelsMu sync.Mutex
	cancels := map[string]context.CancelFunc{}
	defer func() {
		cancelsMu.Lock()
		for _, fn := range cancels {
			fn()
		}
		cancelsMu.Unlock()
	}()

	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 8192), RemotePluginBridgeFrameLimit)
	for scanner.Scan() {
		var frame BridgeFrame
		if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
			diagnostics.Log("warn", "host-tools", "client bridge read error: "+err.Error())
			return
		}
		switch frame.Type {
		case "ping":
			if err := m.sendFrame(stream, BridgeFrame{Type: "pong"}); err != nil {
				return
			}
		case "registered":
			m.recordRegistered(frame.Accepted, frame.Skipped)
		case "cancel":
			cancelsMu.Lock()
			fn := cancels[frame.ID]
			delete(cancels, frame.ID)
			cancelsMu.Unlock()
			if fn != nil {
				fn()
			}
		case "call":
			callID := frame.ID
			toolName := frame.Tool
			args := frame.Arguments
			callCtx, callCancel := context.WithCancel(m.ctx)
			cancelsMu.Lock()
			cancels[callID] = callCancel
			cancelsMu.Unlock()
			go func() {
				defer func() {
					callCancel()
					cancelsMu.Lock()
					delete(cancels, callID)
					cancelsMu.Unlock()
				}()
				result, err := m.invokeLocalTool(callCtx, toolName, args)
				reply := BridgeFrame{Type: "result", ID: callID, Result: result}
				if err != nil {
					reply.Error = err.Error()
					reply.Result = nil
				}
				_ = m.sendFrame(stream, reply)
			}()
		}
	}
}

func (m *clientPluginBridgeManager) recordRegistered(accepted []hostbridge.ToolInfo, skipped []hostbridge.ProxySkipped) {
	m.mu.Lock()
	defer m.mu.Unlock()
	owner := map[string]string{}
	for name, ext := range m.running {
		for _, tool := range ext.ModelTools() {
			if _, exists := owner[tool.Name]; !exists {
				owner[tool.Name] = name
			}
		}
	}
	m.accepted = map[string][]hostbridge.ToolInfo{}
	m.skipped = map[string][]hostbridge.ProxySkipped{}
	for _, item := range accepted {
		p := owner[item.Name]
		m.accepted[p] = append(m.accepted[p], item)
	}
	for _, item := range skipped {
		p := owner[item.Name]
		m.skipped[p] = append(m.skipped[p], item)
	}
}

func (m *clientPluginBridgeManager) invokeLocalTool(ctx context.Context, toolName string, args json.RawMessage) (*mcp.CallToolResult, error) {
	m.mu.Lock()
	var target *hostbridge.External
	for _, ext := range m.running {
		if slices.Contains(ext.Tools(), toolName) {
			target = ext
			break
		}
	}
	m.mu.Unlock()
	if target == nil {
		return nil, errors.New("the requested tool is not available")
	}
	return target.CallForModel(ctx, toolName, args)
}

func (m *clientPluginBridgeManager) snapshot() clientBridgeStatus {
	supported := m.session != nil && m.session.Manifest.Capabilities["client_plugin_bridge"]
	m.mu.Lock()
	connected := m.stream != nil && m.streamReady
	streamErr := m.streamErr
	shared := make(map[string]bool, len(m.shared))
	for k, v := range m.shared {
		shared[k] = v
	}
	running := make(map[string]*hostbridge.External, len(m.running))
	for k, v := range m.running {
		running[k] = v
	}
	problems := make(map[string]string, len(m.problems))
	for k, v := range m.problems {
		problems[k] = v
	}
	accepted := make(map[string][]hostbridge.ToolInfo, len(m.accepted))
	for k, v := range m.accepted {
		accepted[k] = slices.Clone(v)
	}
	skipped := make(map[string][]hostbridge.ProxySkipped, len(m.skipped))
	for k, v := range m.skipped {
		skipped[k] = slices.Clone(v)
	}
	m.mu.Unlock()

	entries, _ := os.ReadDir(m.pluginsDir())
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	items := []clientBridgePluginItem{}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dir := filepath.Join(m.pluginsDir(), entry.Name())
		manifest, err := hostbridge.LoadManifest(dir)
		if err != nil || manifest.Name != entry.Name() || manifest.Kind != hostbridge.KindHost {
			continue
		}
		if !manifest.Supported() || manifest.Unavailable(version.Version, true) != "" || len(manifest.ServerCommand()) == 0 {
			continue
		}
		item := clientBridgePluginItem{
			Name:        manifest.Name,
			DisplayName: manifest.DisplayName,
			Version:     manifest.Version,
			Description: manifest.Description,
			Permissions: manifest.Permissions,
			Shared:      shared[manifest.Name],
			Running:     running[manifest.Name] != nil && running[manifest.Name].Running(),
			Tools:       accepted[manifest.Name],
			Skipped:     skipped[manifest.Name],
			Problem:     problems[manifest.Name],
		}
		if len(item.Tools) == 0 && running[manifest.Name] != nil {
			item.Tools = running[manifest.Name].ToolList()
		}
		items = append(items, item)
	}
	return clientBridgeStatus{
		Supported: supported,
		Connected: connected,
		Plugins:   items,
		Error:     streamErr,
	}
}
