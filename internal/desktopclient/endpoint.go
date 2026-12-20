package desktopclient

import (
	"context"
	"net/http"
	"sync"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate"
)

// State is private to one local listener. In particular, tickets, approval
// requests and native actions never follow a connection to another computer.
type State struct {
	Tickets           sessionTickets
	UIApprovals       UIApprovalBroker
	DiagnosticMu      sync.Mutex
	diagnosticReports eventBudget
	agentNativeQueue  agentNativeQueue
}

type Endpoint struct {
	Updater appupdate.Updater
	*State
	Remote                                   *Gateway
	Profile, ConfigPath, AppUpdateConfigPath string
	Token, Session                           string
	Origin                                   string
	Identity                                 ControllerIdentity
	DesktopEntry, ClientOnly                 bool
	Lifetime                                 func() context.Context
	Shutdown                                 func()
}

func (s *Endpoint) HandoffEntry(w http.ResponseWriter, r *http.Request) {
	if !s.LauncherAuthenticated(w, r) {
		return
	}
	JSONReply(w, map[string]bool{"stopping": true})
	_ = http.NewResponseController(w).Flush()
	go s.Shutdown()
}

func (s *Endpoint) LauncherAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	var input struct {
		Token string `json:"token"`
	}
	if !ReadJSON(w, r, &input) {
		return false
	}
	if !EqualSecret(input.Token, s.Token) {
		http.Error(w, "Launcher refused", http.StatusUnauthorized)
		return false
	}
	return true
}
