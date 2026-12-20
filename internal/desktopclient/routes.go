package desktopclient

import (
	"net/http"
	"net/url"
	"strings"
)

// EndpointSource reads the current controller and selection at request time.
// A mux can outlive a change of selected connection or controller identity.
type EndpointSource func() *Endpoint

func (current EndpointSource) handle(mux RouteRegistrar, pattern string, fn func(*Endpoint, http.ResponseWriter, *http.Request)) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { fn(current(), w, r) })
}

// Routes registers shell actions on this listener. The full workbench adds
// its workload handlers to the same mux before serving requests.
func (current EndpointSource) Routes() *DiscoverableMux {
	mux := NewDiscoverableMux()
	mux.HandleFunc("GET /api/agent/routes", func(w http.ResponseWriter, r *http.Request) {
		JSONReply(w, mux.Routes())
	})
	current.agentNativeRoutes(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { JSONReply(w, map[string]bool{"ready": true}) })
	mux.HandleFunc("POST /api/launch", func(w http.ResponseWriter, r *http.Request) {
		s := current()
		var input struct {
			Token         string `json:"token"`
			RemoteDesktop bool   `json:"remote_desktop,omitempty"`
			OwnerPID      int    `json:"owner_pid,omitempty"`
			TrustedView   bool   `json:"trusted_view,omitempty"`
		}
		if !ReadJSON(w, r, &input) {
			return
		}
		if !EqualSecret(input.Token, s.Token) {
			http.Error(w, "Launcher refused", http.StatusUnauthorized)
			return
		}
		// The full gateway registers its native window separately. A remote
		// client has no owner watcher and checks the live PID here.
		if input.TrustedView && (input.RemoteDesktop || !(s.DesktopEntry || s.ClientOnly && ValidWindowOwner(input.OwnerPID))) {
			http.Error(w, "Launcher refused", http.StatusBadRequest)
			return
		}
		scope := TicketPlain
		switch {
		case input.RemoteDesktop:
			scope = TicketRemoteDesktop
		case input.TrustedView:
			scope = TicketTrustedView
		}
		ticket := s.IssueScopedTicket(scope)
		JSONReply(w, LaunchResponse{ConfigPath: s.ConfigPath, ClientOnly: s.ClientOnly, DesktopGateway: s.DesktopEntry, SessionID: DesktopSessionID(), URL: s.Origin + "/?launch=" + RandomToken()[:8] + "#" + ticket, Controller: s.Identity})
	})
	if s := current(); s.DesktopEntry || s.ClientOnly {
		current.handle(mux, "POST /api/handoff", (*Endpoint).HandoffEntry)
	}
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, r *http.Request) {
		s := current()
		var v struct {
			Token string `json:"token"`
		}
		if !ReadJSON(w, r, &v) {
			return
		}
		scope, ok := s.ConsumeScopedTicket(v.Token)
		if !ok {
			http.Error(w, "访问凭证无效，请从 Cage 应用重新打开。", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: s.CookieName(), Value: s.Session, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 86400 * 30})
		// Reusing a WebView's cookie store must not combine capabilities
		// from earlier launches. A new ticket replaces the whole view.
		setView := func(suffix, proof string, grant bool) {
			cookie := &http.Cookie{Name: s.CookieName() + suffix, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1}
			if grant {
				cookie.Value, cookie.MaxAge = proof, 86400*30
			} else if _, err := r.Cookie(cookie.Name); err != nil {
				return
			}
			http.SetCookie(w, cookie)
		}
		setView("-remote-desktop", RemoteDesktopProof(s.Token), scope == TicketRemoteDesktop)
		setView("-desktop", TrustedViewProof(s.Token), scope == TicketTrustedView)
		JSONReply(w, map[string]bool{"ok": true})
	})
	current.handle(mux, "POST /api/diagnostics/events", (*Endpoint).DiagnosticEvent)
	current.handle(mux, "GET /api/client/about", (*Endpoint).AppAbout)
	current.handle(mux, "POST /api/client/about", (*Endpoint).AppAbout)
	current.handle(mux, "GET /api/client/language", (*Endpoint).InterfaceLanguage)
	current.handle(mux, "POST /api/client/language", (*Endpoint).InterfaceLanguage)
	current.handle(mux, "GET /api/client/notifications", (*Endpoint).NotificationPreferences)
	current.handle(mux, "POST /api/client/notifications", (*Endpoint).NotificationPreferences)
	current.handle(mux, "GET /api/client/approvals/events", (*Endpoint).HostApprovalEvents)
	current.handle(mux, "POST /api/client/approvals/{id}", (*Endpoint).HostApprovalRespond)
	current.handle(mux, "GET /api/client/browser-extensions", (*Endpoint).LocalBrowserExtensions)
	current.handle(mux, "POST /api/client/browser-extensions", (*Endpoint).LocalBrowserExtensions)
	mux.Handle("GET /", WebHandler())
	return mux
}

// LocalRoutes belongs to the full application. Requests for local-only
// resources must never fall through to a selected remote host.
type LocalRoutes struct {
	PluginView        http.HandlerFunc
	CheckInstallation func() error
	AuthenticateCLI   func(*http.Request) bool
	Serve             http.HandlerFunc
}

// Handler authenticates each request against the host listener before
// delegating any business API to a selected connection.
func (current EndpointSource) Handler(mux *DiscoverableMux, local *LocalRoutes) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := current()
		origin, err := url.Parse(s.Origin)
		if err != nil || r.Host != origin.Host {
			http.Error(w, "Host refused", 403)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' ws://"+origin.Host+"; img-src 'self' data: blob:; media-src 'self' blob:; font-src 'self'; object-src 'none'; frame-src "+s.Origin+HostViewPrefix+"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		if (r.Method != "GET" && r.Method != "HEAD") || strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			if r.Header.Get("Origin") != s.Origin {
				http.Error(w, "Origin refused", 403)
				return
			}
		}
		// A plugin's page belongs to the currently selected workload (local or
		// sandbox-proxied from the active remote host), and sets its own headers.
		if strings.HasPrefix(r.URL.Path, HostViewPrefix) {
			if s.RouteRemotePluginView(w, r) {
				return
			}
			if local == nil {
				http.NotFound(w, r)
				return
			}
			local.PluginView(w, r)
			return
		}
		// Launcher-token routes are handled only by this listener, never by a
		// selected workload. They perform their own authentication.
		if strings.HasPrefix(r.URL.Path, "/api/desktop-local/") || r.URL.Path == "/api/desktop-owner" {
			if (strings.HasPrefix(r.URL.Path, "/api/desktop-local/") && (s.DesktopEntry || s.ClientOnly)) || (r.URL.Path == "/api/desktop-owner" && !s.DesktopEntry) {
				http.NotFound(w, r)
				return
			}
			mux.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api/remote/manifest" && (s.DesktopEntry || s.ClientOnly) {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/session" && r.URL.Path != "/api/launch" && r.URL.Path != "/api/handoff" {
			c, e := r.Cookie(s.CookieName())
			if e != nil || !EqualSecret(c.Value, s.Session) {
				http.Error(w, "请从 Cage 应用重新打开工作台", 401)
				return
			}
		}
		// Shell preferences and metadata belong to this computer, even while an
		// SSH workload is selected. They use local session authentication.
		if r.URL.Path == "/api/client/about" || r.URL.Path == "/api/client/language" || r.URL.Path == "/api/client/notifications" ||
			r.URL.Path == "/api/client/approvals/events" || strings.HasPrefix(r.URL.Path, "/api/client/approvals/") {
			mux.ServeHTTP(w, r)
			return
		}
		if local != nil && !s.DesktopEntry && !s.ClientOnly && strings.HasPrefix(r.URL.Path, "/api/") {
			if err := local.CheckInstallation(); err != nil {
				http.Error(w, "安装记录无法读取，请保留现有数据", http.StatusConflict)
				return
			}
		}
		// A route query with a selected generation belongs to that workload.
		// Never serve the local list in response to an expired selection.
		selection := RequestConnection(r)
		if strings.HasPrefix(r.URL.Path, "/api/agent/native") || (r.URL.Path == "/api/agent/routes" && (selection == "" || selection == "local")) {
			mux.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/api/host-cli" {
			if local == nil || s.DesktopEntry || s.ClientOnly || !local.AuthenticateCLI(r) {
				http.Error(w, "Local CLI authentication required", http.StatusForbidden)
				return
			}
		} else if strings.HasPrefix(r.URL.Path, "/api/mobile/") {
			// Device trust is scoped to this host. Never forward a paired phone
			// into a different host selected by the desktop SSH client.
			if s.DesktopEntry && !s.ClientOnly && s.Remote != nil && s.Remote.Desktop != nil && r.Header.Get(ConnectionHeader) != "" {
				// The desktop's own viewer pins the selected local workload's
				// connection generation. routeRemote checks the acquired target.
				if s.RouteRemote(w, r) {
					return
				}
			}
			if s.ClientOnly || s.DesktopEntry {
				http.Error(w, "请连接运行 Cage 环境的主机", http.StatusConflict)
				return
			}
		} else if s.RouteRemote(w, r) {
			return
		}
		if local == nil {
			mux.ServeHTTP(w, r)
			return
		}
		local.Serve(w, r)
	})
}
