package workbench

import (
	"net/http"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/managed"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

// A single state belongs to the listener, across all requests and connection
// changes. The workload owns its lifetime, accounts and environment.
func (s *Server) endpoint() *desktopclient.Endpoint {
	return &desktopclient.Endpoint{
		Updater: managed.Updater(), State: &s.clientState, Remote: s.remote, Profile: s.profile,
		ConfigPath: s.configPath, AppUpdateConfigPath: s.appUpdateConfigPath,
		Origin: s.origin, Token: s.token, Session: s.session,
		Identity: s.identity, DesktopEntry: s.desktopEntry, ClientOnly: s.clientOnly,
		Lifetime: s.lifetimeContext, Shutdown: func() { s.shutdown() },
	}
}
func (s *Server) cookieName() string                  { return s.endpoint().CookieName() }
func (s *Server) hasTrustedView(r *http.Request) bool { return s.endpoint().HasTrustedView(r) }
func (s *Server) hasPluginControlView(r *http.Request) bool {
	return s.endpoint().HasPluginControlView(r)
}
func (s *Server) issueTicket() string     { return s.endpoint().IssueTicket() }
func (s *Server) hostViewProfile() string { return s.endpoint().HostViewProfile() }

type DesktopLocalController = desktopclient.DesktopLocalController

type DesktopLocalStatus = desktopclient.DesktopLocalStatus

type ClientContext = desktopclient.ClientContext
