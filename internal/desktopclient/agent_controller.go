package desktopclient

// The agent adapter uses the same authenticated local workload as the desktop.
// It never follows the desktop gateway's currently selected remote connection.
import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
)

type AgentError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	NextAction string `json:"next_action"`
	Retryable  bool   `json:"retryable"`
	HTTPStatus int    `json:"http_status,omitempty"`
	MeasuredIP string `json:"measured_ip,omitempty"`
}

func (e *AgentError) Error() string { return e.Message }

const (
	AccountMissingRecovery      = "account-missing"
	AgentCapabilitiesRecovery   = "capabilities"
	AgentInitializationRecovery = "initialization.set"
)

// agentResponseError maps a controller response. Its recovery header names a
// more specific next step than the status code alone.
func AgentResponseError(code int, recovery string) *AgentError {
	e := AgentHTTPError(code)
	if code == http.StatusLocked && recovery == AccountMissingRecovery {
		e.Code = "account_missing"
		e.Message = "Create the Cage account before configuring the environment."
		e.NextAction = "account.create"
	}
	return e
}

func AgentHTTPError(code int) *AgentError {
	e := &AgentError{Code: "request_rejected", Message: "Cage rejected the operation. Check the input and run doctor.", NextAction: "doctor", HTTPStatus: code}
	switch code {
	case 401:
		// service.start reuses a running controller, so it cannot renew a
		// rejected session.
		e.Code = "authentication_failed"
		e.Message = "The controller rejected this session. Reopen the workbench from the Cage app, then retry."
		e.NextAction = "open_desktop"
	case 423:
		e.Code = "account_locked"
		e.Message = "Unlock Cage before configuring the environment."
		e.NextAction = "account.unlock"
	case 403:
		e.Code = "user_action_required"
		e.Message = "This operation requires a local system or account action."
		e.NextAction = "open_desktop"
	case 409:
		e.Code = "state_conflict"
		e.Message = "The environment state does not permit this operation. Read status before retrying."
		e.NextAction = "status"
	case 410:
		e.Code = "job_not_found"
		e.Message = "The original job is no longer available. Inspect state before submitting again."
		e.NextAction = "status"
	case 404:
		e.Code = "unsupported_operation"
		e.Message = "This controller or guest does not support the operation."
		e.NextAction = "capabilities"
	case 429, 503:
		e.Code = "service_busy"
		e.NextAction = "status"
		e.Retryable = true
	}
	return e
}

// A native launcher can spell the same profile directory through a system
// alias (such as /tmp on macOS). Keep the configuration filename pinned.
func SameControllerConfig(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	if filepath.Base(a) != filepath.Base(b) {
		return false
	}
	left, err := os.Stat(filepath.Dir(a))
	if err != nil {
		return false
	}
	right, err := os.Stat(filepath.Dir(b))
	return err == nil && os.SameFile(left, right)
}

func AgentCheckController(c *Controller, configPath string) error {
	want, err := CurrentController()
	if err != nil || !want.Matches(c.Launch.Controller) || c.Launch.DesktopGateway || c.Launch.ClientOnly {
		return &AgentError{Code: "controller_mismatch", Message: "Use the CLI shipped with the running workload. No controller was replaced.", NextAction: "open_desktop"}
	}
	if !SameControllerConfig(c.Launch.ConfigPath, configPath) {
		return &AgentError{Code: "config_path_mismatch", Message: "This directory's controller uses a different configuration filename. Use its original absolute config path.", NextAction: "doctor"}
	}
	return nil
}

func AgentConnect(ctx context.Context, configPath string) (*Controller, error) {
	c, err := ConnectController(filepath.Dir(configPath))
	if err != nil {
		return nil, &AgentError{Code: "service_unavailable", Message: "The local Cage controller is unavailable. Run the top-level command cage agent service.start (not call), open the Cage app, or run doctor.", NextAction: "service.start"}
	}
	fail := func(err error) (*Controller, error) { c.Close(); return nil, err }
	if err := AgentCheckController(c, configPath); err != nil {
		return fail(err)
	}
	u, _ := url.Parse(c.Launch.URL)
	code, err := c.CallContext(ctx, "POST", "/api/session", map[string]string{"token": u.Fragment}, nil)
	if err != nil || code != 200 {
		return fail(AgentHTTPError(401))
	}
	c.SetTrustedViewCookie(u)
	return c, nil
}
