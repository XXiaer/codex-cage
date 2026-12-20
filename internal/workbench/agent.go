package workbench

// The agent adapter uses the same authenticated local workload as the desktop.
// It never follows the desktop gateway's currently selected remote connection.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

type AgentError = desktopclient.AgentError

// AgentStartService starts only an absent service. It never hands off, upgrades
// or stops an existing controller as a side effect of an agent call.
func AgentStartService(ctx context.Context, configPath string) error {
	profile := filepath.Dir(configPath)
	// A simultaneous start can hold the profile lock before publishing its
	// control record. Reuse that controller once it is ready.
	c, err := desktopclient.WaitControllerReady(ctx, profile)
	if errors.Is(err, desktopclient.ErrControllerUnavailable) {
		c, err = workloadLauncher.StartController(ctx, configPath)
		if err != nil {
			if ctx.Err() != nil {
				return &AgentError{Code: "service_start_timeout", Message: "The controller has not become ready. It may still be starting.", NextAction: "doctor", Retryable: true}
			}
			return &AgentError{Code: "service_start_failed", Message: "Cage could not start its controller.", NextAction: "doctor"}
		}
	} else if err != nil {
		return &AgentError{Code: "service_unavailable", Message: "The controller cannot be authenticated. Preserve its data and inspect diagnostics.", NextAction: "doctor"}
	}
	defer c.Close()
	return desktopclient.AgentCheckController(c, configPath)
}

func (s *Server) agentRoutes(mux desktopclient.RouteRegistrar) {
	mux.HandleFunc("GET /api/agent/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		job, ok := s.jobs.find(r.PathValue("id"))
		if !ok {
			http.Error(w, "Original job no longer available", http.StatusGone)
			return
		}
		jsonReply(w, job)
	})
	mux.HandleFunc("POST /api/agent/settings", s.agentSettings)
}

type lockedAgentStatus struct {
	AccountLocked bool           `json:"account_locked"`
	Ready         bool           `json:"ready"`
	Running       bool           `json:"vm_running"`
	NetworkOpen   bool           `json:"network_open"`
	NetworkPaused bool           `json:"network_paused"`
	Job           lockedAgentJob `json:"job"`
}

// This view is also used inside locked status responses. Only these fields may
// cross the account lock. In particular Job.Message can contain app titles or paths.
type lockedAgentJob struct {
	AccountLocked bool                 `json:"account_locked"`
	ID            string               `json:"id"`
	Kind          string               `json:"kind"`
	Initiator     string               `json:"initiator,omitempty"`
	Running       bool                 `json:"running"`
	Message       string               `json:"message"`
	Error         string               `json:"error,omitempty"`
	Canceled      bool                 `json:"canceled,omitempty"`
	CanceledBy    string               `json:"canceled_by,omitempty"`
	SupersededBy  string               `json:"superseded_by,omitempty"`
	SetupProgress *lockedSetupProgress `json:"setup_progress,omitempty"`
}

type lockedSetupProgress struct {
	Phase    string `json:"phase"`
	Received *int64 `json:"received,omitempty"`
	Total    int64  `json:"total,omitempty"`
}

// lockedAgentRead lets an agent keep following its job and the environment's
// readiness after the shared account was locked mid-job, for example when the
// desktop window quit. Other requests, including the workbench's own polling,
// keep receiving 423 so the window still shows its lock screen.
func (s *Server) lockedAgentRead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get(desktopclient.JobInitiatorHeader) != desktopclient.JobInitiatorAgent {
		return false
	}
	if r.URL.Path == "/api/status" {
		running := s.vmRunning()
		job := lockedJob(s.jobs.snapshot())
		s.mu.Lock()
		view := lockedAgentStatus{AccountLocked: true, Ready: s.ready, Running: running, NetworkOpen: s.networkOpenLocked(time.Now()), NetworkPaused: s.networkPaused, Job: job}
		s.mu.Unlock()
		jsonReply(w, view)
		return true
	}
	id, ok := strings.CutPrefix(r.URL.Path, "/api/agent/jobs/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return false
	}
	job, found := s.jobs.find(id)
	if !found {
		http.Error(w, "Original job no longer available", http.StatusGone)
		return true
	}
	jsonReply(w, lockedJob(job))
	return true
}

func lockedJob(job Job) lockedAgentJob {
	view := lockedAgentJob{
		AccountLocked: true, ID: job.ID, Kind: job.Kind, Initiator: job.Initiator,
		Running: job.Running, Canceled: job.Canceled, CanceledBy: job.CanceledBy,
		SupersededBy: job.SupersededBy,
	}
	switch {
	case job.Running:
		view.Message = "进行中"
	case job.Canceled:
		view.Message = "已取消"
	case job.Error != "":
		view.Message = "操作失败"
		view.Error = "解锁 Cage 后可查看失败原因"
	case job.ID != "":
		view.Message = "已完成"
	}
	if p := job.SetupProgress; p != nil {
		switch p.Phase {
		case "image", "packages", "tools", "services":
			view.SetupProgress = &lockedSetupProgress{Phase: p.Phase, Received: p.Received, Total: p.Total}
		}
	}
	return view
}

func (s *Server) agentSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Patch           map[string]json.RawMessage `json:"patch"`
		DryRun          bool                       `json:"dry_run"`
		SaveStaticDraft bool                       `json:"save_static_draft"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if home, ok := in.Patch["browser_home_url"]; ok && !in.DryRun {
		if len(in.Patch) != 1 {
			w.Header().Set("X-Cage-Recovery", "browser.preferences.set")
			http.Error(w, "Change browser_home_url through browser.preferences.set separately from environment settings", 400)
			return
		}
		var value string
		if json.Unmarshal(home, &value) != nil {
			http.Error(w, "Invalid browser_home_url", 400)
			return
		}
		s.saveBrowserHome(w, r, value)
		return
	}
	if len(in.Patch) == 0 {
		http.Error(w, "patch must contain at least one setting", 400)
		return
	}
	propose := func() (savedProfile, error) {
		old, err := loadConfig(s.configPath)
		if err != nil {
			return savedProfile{}, err
		}
		s.mu.Lock()
		p := s.preferences
		s.mu.Unlock()
		data, _ := json.Marshal(settingsView(old, p))
		fields := map[string]json.RawMessage{}
		_ = json.Unmarshal(data, &fields)
		if err := mergeAgentSettings(fields, in.Patch); err != nil {
			return savedProfile{}, err
		}
		data, _ = json.Marshal(fields)
		var input Settings
		d := json.NewDecoder(bytes.NewReader(data))
		d.DisallowUnknownFields()
		if d.Decode(&input) != nil {
			return savedProfile{}, errors.New("unknown setting or invalid value")
		}
		if _, err := validateBrowserHome(input.BrowserHomeURL); err != nil {
			return savedProfile{}, err
		}
		c, p, err := proposedSettings(input, old, s.profile)
		return savedProfile{Config: c, Preferences: p}, err
	}
	// Validate even when a different job is running; the real mutation reloads
	// current settings only after acquiring the shared operation lock.
	v, err := propose()
	if err != nil {
		requestError(w, err)
		return
	}
	if in.DryRun {
		jsonReply(w, settingsView(v.Config, v.Preferences))
		return
	}
	s.launchRequest(w, r, "settings", func() error {
		v, err := propose()
		if err != nil {
			return err
		}
		return s.applyWithOptions(v, true, in.SaveStaticDraft)
	})
}

// An exit_policy patch must retain its existing IP/region anchor when only one
// field changes. Null never clears a setting implicitly.
func mergeAgentSettings(current, patch map[string]json.RawMessage) error {
	for key, value := range patch {
		value = bytes.TrimSpace(value)
		if bytes.Equal(value, []byte("null")) {
			return errors.New("settings cannot be null")
		}
		var nested map[string]json.RawMessage
		if len(value) > 0 && value[0] == '{' && json.Unmarshal(value, &nested) == nil {
			existing := map[string]json.RawMessage{}
			_ = json.Unmarshal(current[key], &existing)
			if existing == nil {
				existing = map[string]json.RawMessage{}
			}
			if err := mergeAgentSettings(existing, nested); err != nil {
				return err
			}
			value, _ = json.Marshal(existing)
		}
		current[key] = value
	}
	return nil
}
