package desktopclient

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"runtime"
	"strings"
	"sync"

	"github.com/Lee-xeo/Claude-Cage/internal/desktop"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

type Gateway struct {
	mu             sync.Mutex
	remote         bool
	ClientOnly     bool
	ClientShares   map[string]*clientProjectGrant
	pluginServices *remotePluginSessionServices
	approvalAsk    func(context.Context, string, string) (desktop.Scope, bool)
	UIApprovalAsk  func(context.Context, UIApprovalRequest) (desktop.Scope, bool)
	Store          *remotehost.Store
	Manager        *remotehost.Manager
	Desktop        *DesktopGateway
}

func NewGateway(profile string) *Gateway {
	store := remotehost.NewStore(profile)
	return &Gateway{Store: store, Manager: remotehost.NewManager(store)}
}

func (g *Gateway) Close() {
	if g.Desktop != nil {
		g.Desktop.Close()
	}
	_ = g.Manager.Close()
	g.DrainClosedClientShares()
	g.closeRemotePluginServices()
}

func (g *Gateway) IsRemote() bool {
	if g.ClientOnly {
		return g.Manager.Snapshot().ConnectionID != ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.remote
}

func (g *Gateway) SetRemote(remote bool) {
	g.mu.Lock()
	g.remote = remote
	g.mu.Unlock()
}

func (g *Gateway) Context() ClientContext {
	if g.Desktop != nil {
		return g.Desktop.Context()
	}
	result := ClientContext{Mode: "local", ConnectionID: "local", ClientPlatform: runtime.GOOS, ServerPlatform: runtime.GOOS}
	result.ClientOnly = g.ClientOnly
	result.State = g.Manager.Snapshot()
	// The lightweight client cannot fall back to a local environment.
	// Use the same snapshot for the selected host and its generation.
	if g.ClientOnly {
		if result.State.ConnectionID == "" {
			result.Mode, result.ConnectionID, result.ServerPlatform = "none", "", ""
			return result
		}
	} else if !g.IsRemote() {
		return result
	}
	result.Mode, result.ConnectionID = "remote", result.State.ConnectionID
	result.HostID, result.InstanceID = result.State.HostID, result.State.InstanceID
	result.ServerPlatform = "linux"
	if hosts, err := g.Store.List(); err == nil {
		for _, host := range hosts {
			if host.ID == result.HostID {
				result.Name = host.Name
				result.ServerPlatform = host.Platform
				if host.HostKey != nil {
					result.HostFingerprint = host.HostKey.Fingerprint
				}
				break
			}
		}
	}
	if result.State.Manifest != nil {
		result.ServerPlatform = result.State.Manifest.Platform
	}
	return result
}

type clientConnectRequest struct {
	HostID     string `json:"host_id"`
	Deploy     bool   `json:"deploy,omitempty"`
	Passphrase string `json:"passphrase"`
}

type clientDisconnectRequest struct {
	ConnectionID string `json:"connection_id"`
}

func (s *Endpoint) ClientRequest(w http.ResponseWriter, r *http.Request) {
	g := s.Remote
	if g == nil {
		http.Error(w, "远程连接服务不可用", 503)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/client/")
	if path == "ssh-config" {
		s.clientSSHConfig(w, r)
		return
	}
	if path == "browser-extensions" && (r.Method == http.MethodGet || r.Method == http.MethodPost) {
		s.LocalBrowserExtensions(w, r)
		return
	}
	if path == "project-shares" || strings.HasPrefix(path, "project-shares/") {
		s.clientProjectShareRequest(w, r, path)
		return
	}
	if path == "plugins/sync" || path == "plugins/bridge" {
		s.clientPluginsRequest(w, r, path)
		return
	}
	if path == "commit" || path == "disconnect" || path == "local" {
		defer g.DrainClosedClientShares()
		defer g.drainClosedRemotePluginServices()
	}
	if g.Desktop != nil && g.Desktop.handle(path, w, r) {
		return
	}
	switch {
	case r.Method == "GET" && path == "context":
		JSONReply(w, g.Context())
	case r.Method == "GET" && path == "connection":
		JSONReply(w, g.Context().State)
	case r.Method == "GET" && path == "hosts":
		hosts, err := g.Store.List()
		if err != nil {
			RequestError(w, err)
			return
		}
		JSONReply(w, map[string]any{"hosts": hosts})
	case (r.Method == "POST" && path == "hosts") || (r.Method == "PUT" && strings.HasPrefix(path, "hosts/")):
		var host remotehost.HostProfile
		if !ReadJSON(w, r, &host) {
			return
		}
		if r.Method == "PUT" {
			host.ID = strings.TrimPrefix(path, "hosts/")
		} else {
			host.ID = ""
		}
		if g.Desktop != nil {
			g.Desktop.change.Lock()
			defer g.Desktop.change.Unlock()
		}
		if host.ID != "" && g.hostInUse(host.ID) {
			http.Error(w, "请先断开这台主机，再修改连接配置", 409)
			return
		}
		saved, err := g.Store.Upsert(host)
		if err != nil {
			RequestError(w, err)
			return
		}
		JSONReply(w, saved)
	case r.Method == "DELETE" && strings.HasPrefix(path, "hosts/"):
		id := strings.TrimPrefix(path, "hosts/")
		if g.Desktop != nil {
			g.Desktop.change.Lock()
			defer g.Desktop.change.Unlock()
		}
		if g.hostInUse(id) {
			http.Error(w, "请先断开这台主机，再删除本机连接配置", 409)
			return
		}
		if err := g.Store.Delete(id); err != nil {
			RequestError(w, err)
			return
		}
		JSONReply(w, map[string]bool{"ok": true})
	case r.Method == "POST" && path == "connect":
		var input clientConnectRequest
		if !ReadJSON(w, r, &input) {
			return
		}
		secret := []byte(input.Passphrase)
		input.Passphrase = ""
		state, err := g.Manager.Connect(input.HostID, remotehost.ConnectSecrets{Passphrase: secret, Deploy: input.Deploy})
		clear(secret)
		if err != nil {
			clear(secret)
			RequestError(w, err)
			return
		}
		if !g.ClientOnly {
			g.SetRemote(true)
		}
		w.WriteHeader(http.StatusAccepted)
		JSONReply(w, state)
	case r.Method == "POST" && (path == "disconnect" || path == "local"):
		if path == "local" && g.ClientOnly {
			http.Error(w, "轻量客户端仅连接远程环境", 409)
			return
		}
		var input clientDisconnectRequest
		if !ReadJSON(w, r, &input) {
			return
		}
		if err := g.Manager.Disconnect(input.ConnectionID); err != nil {
			RequestError(w, err)
			return
		}
		if path == "local" {
			g.SetRemote(false)
		}
		JSONReply(w, g.Context())
	default:
		http.NotFound(w, r)
	}
}

func (g *Gateway) hostInUse(id string) bool {
	c := g.Context()
	inUse := func(state remotehost.ConnectionState) bool {
		return state.HostID == id && (state.State == "connecting" || state.State == "connected")
	}
	return inUse(c.State) || (c.Candidate != nil && inUse(c.Candidate.Connection))
}

func RequestConnection(r *http.Request) string {
	if value := r.Header.Get(ConnectionHeader); value != "" {
		return value
	}
	return r.URL.Query().Get("connection")
}

// routeRemote runs after local Host/Origin/session authentication and before
// the local account gate. Only business API requests cross SSH: neither the
// remote server's scripts nor its bootstrap/update routes enter the client.
func (s *Endpoint) RouteRemote(w http.ResponseWriter, r *http.Request) bool {
	if s.Remote == nil || !strings.HasPrefix(r.URL.Path, "/api/") {
		return false
	}
	if strings.HasPrefix(r.URL.Path, "/api/client/") {
		s.ClientRequest(w, r)
		return true
	}
	switch r.URL.Path {
	case "/api/session", "/api/launch", "/api/handoff":
		return false
	case "/api/remote/manifest":
		if s.Remote.Desktop != nil {
			http.NotFound(w, r)
			return true
		}
		return false
	}
	if r.URL.Path == "/api/diagnostics/events" {
		return false
	}
	var session *remotehost.Session
	remote := true
	var err error
	if desktop := s.Remote.Desktop; desktop != nil {
		session, remote, err = desktop.acquire(RequestConnection(r))
	} else if !s.Remote.IsRemote() {
		if s.ClientOnly && r.URL.Path != "/api/diagnostics/events" {
			http.Error(w, "请先连接远程主机", 409)
			return true
		}
		if id := RequestConnection(r); id != "" && id != "local" {
			http.Error(w, "连接已经切换，请重新打开当前工作台", 409)
			return true
		}
		return false
	} else {
		session, err = s.Remote.Manager.Acquire(RequestConnection(r))
	}
	// The local transport authenticates to its controller on behalf of the
	// gateway. Check the requesting window before forwarding that credential.
	if !remote && strings.HasPrefix(r.URL.Path, "/api/host-tools/approvals/") && r.URL.Path != "/api/host-tools/approvals/channel" && !s.approvalFromWindow(r) {
		http.Error(w, "请在本机 Cage 窗口处理授权请求", http.StatusForbidden)
		return true
	}
	if remote && (r.URL.Path == "/api/projects/client-share" || r.URL.Path == "/api/host-tools/approvals/channel" || r.URL.Path == "/api/host-tools/approvals/events" || strings.HasPrefix(r.URL.Path, "/api/host-tools/approvals/") || r.URL.Path == "/api/host-tools/client-bridge") {
		http.NotFound(w, r)
		return true
	}
	if remote && r.Method == http.MethodPost && (r.URL.Path == "/api/host-tools" || r.URL.Path == "/api/host-tools/sync" || r.URL.Path == "/api/host-tools/drafts/install" || r.URL.Path == "/api/host-tools/drafts/discard") && !s.HasTrustedView(r) {
		http.Error(w, "请在本机 Cage 窗口管理远程插件", http.StatusForbidden)
		return true
	}
	if r.URL.Path == "/api/agent-awake" && (remote || r.Method == http.MethodPost && !s.HasTrustedView(r)) {
		http.Error(w, "请切换到本机 Mac 环境管理 Agent 防休眠", http.StatusForbidden)
		return true
	}
	if remote && (r.URL.Path == "/api/environment/storage" || r.URL.Path == "/api/environment/storage/recover") {
		http.Error(w, "请在虚拟机所在电脑上调整环境存储", http.StatusForbidden)
		return true
	}
	if err != nil {
		http.Error(w, "连接不可用或已切换，请重新选择工作环境", 409)
		return true
	}
	if remote && session != nil {
		s.Remote.ensureRemotePluginServices(session, s.Remote.Context().Name, s.HostViewProfile())
	}
	if r.URL.Path == "/api/diagnostics/export" {
		if !s.DiagnosticMu.TryLock() {
			http.Error(w, "正在导出另一份诊断包，请稍候", http.StatusConflict)
			return true
		}
		defer s.DiagnosticMu.Unlock()
	}
	if remote && strings.HasPrefix(r.URL.Path, "/api/mobile/") {
		http.Error(w, "手机只连接当前电脑的 Cage 环境", http.StatusForbidden)
		return true
	}
	if remote && (r.URL.Path == "/api/mobile-pair" || strings.HasPrefix(r.URL.Path, "/api/mobile-pair/")) {
		http.Error(w, "请切换到这台电脑的本机环境，再管理手机配对", http.StatusForbidden)
		return true
	}
	if remote && r.Method == "GET" && r.URL.Path == "/api/browser/files/saved" {
		profile, err := ClientDownloadProfile(s.Profile, ClientContext{Mode: "remote", InstanceID: session.Ref.InstanceID})
		if err != nil {
			RequestError(w, err)
			return true
		}
		ServeSavedDownloads(w, profile)
		return true
	}
	target, err := url.Parse(session.Origin)
	if err != nil {
		http.Error(w, "远程入口无效", 502)
		return true
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(session.Context, cancel)
	defer func() { stop(); cancel() }()
	proxy := &httputil.ReverseProxy{
		Transport:     session.Transport,
		FlushInterval: -1,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.Host = target.Host
			p.Out.Header.Del(ConnectionHeader)
			query := p.Out.URL.Query()
			query.Del("connection")
			p.Out.URL.RawQuery = query.Encode()
		},
		ModifyResponse: func(response *http.Response) error {
			response.Header.Del("Set-Cookie")
			response.Header.Del("Content-Security-Policy")
			response.Header.Del("Access-Control-Allow-Origin")
			response.Header.Set("X-Content-Type-Options", "nosniff")
			if response.StatusCode == http.StatusOK && response.Request.URL.Path == "/api/diagnostics/export" && strings.HasPrefix(response.Header.Get("Content-Type"), "application/zip") {
				return s.AddDesktopDiagnosticResponse(response)
			}
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				return errors.New("remote redirects are refused")
			}
			if downloadID := strings.TrimSuffix(strings.TrimPrefix(response.Request.URL.Path, "/api/browser/files/downloads/"), "/content"); strings.HasSuffix(response.Request.URL.Path, "/content") && BrowserFileID.MatchString(downloadID) {
				name := "download"
				_, parameters, err := mime.ParseMediaType(response.Header.Get("Content-Disposition"))
				if err == nil && BrowserDownloadName(parameters["filename"]) {
					name = parameters["filename"]
				}
				response.Header.Set("Content-Type", "application/octet-stream")
				response.Header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
				return nil
			}
			if response.StatusCode != http.StatusSwitchingProtocols && response.StatusCode != http.StatusNoContent {
				contentType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
				if err != nil {
					return errors.New("remote response has no supported content type")
				}
				switch contentType {
				case "application/json", "text/plain", "text/event-stream", "application/octet-stream", "application/zip", "image/png", "image/jpeg", "image/webp":
				case "application/x-tar":
					id, ok := strings.CutPrefix(r.URL.Path, "/api/clipboard/files/")
					if !ok || !BrowserFileID.MatchString(id) || r.Method != http.MethodGet || response.StatusCode != http.StatusOK {
						return errors.New("remote archive is only allowed for clipboard file downloads")
					}
				case "image/svg+xml":
					if r.Method != http.MethodGet || r.URL.Path != HostPluginIconPath || response.StatusCode != http.StatusOK {
						return errors.New("remote SVG is only allowed for plugin icons")
					}
					// The gateway strips upstream policies. Apply our own sandbox to the icon.
					response.Header.Set("Content-Security-Policy", HostPluginIconCSP)
				default:
					return errors.New("remote active content is refused")
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "远程连接已中断；已提交的操作请重连后核对", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
	return true
}
