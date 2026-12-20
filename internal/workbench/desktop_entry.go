package workbench

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// DesktopFiles routes native calls that captured a selected connection.
// Plain CLI operations and older clients using the legacy "local" identity
// continue to address the original workload profile.
func DesktopFiles(fullConfig, connection string) desktopclient.NativeFiles {
	if connection != "" && connection != "local" {
		entry := desktopclient.DesktopConfigPath(fullConfig)
		if _, err := os.Lstat(filepath.Join(filepath.Dir(entry), "control.json")); !os.IsNotExist(err) {
			return desktopclient.NativeFiles{ConfigPath: entry, ConnectionID: connection}
		}
	}
	return desktopclient.NativeFiles{ConfigPath: fullConfig, ConnectionID: connection}
}

func DesktopEntry(fullConfig string, opts DesktopOptions) (DesktopResult, error) {
	// Explicit legacy recovery opens its own already-authenticated UI so the
	// user can save active work before switching backend versions.
	if opts.UseExisting {
		c, err := desktopclient.ConnectController(filepath.Dir(fullConfig))
		if err == nil {
			defer c.Close()
			want, err := desktopclient.CurrentController()
			if err != nil {
				return DesktopResult{}, err
			}
			if !want.Matches(c.Launch.Controller) {
				return DesktopResult{Status: "existing", URL: c.Launch.URL, Controller: c.Launch.Controller, Legacy: c.Launch.Controller.Protocol == 0}, nil
			}
		} else if !errors.Is(err, desktopclient.ErrControllerUnavailable) {
			return DesktopResult{}, err
		}
	}
	if opts.CompleteUpdate {
		if _, err := PrepareDesktopUpdate(fullConfig, true); err != nil {
			return DesktopResult{}, err
		}
		opts.CompleteUpdate = false
	}
	profile := filepath.Dir(desktopclient.DesktopConfigPath(fullConfig))
	return workloadLauncher.DesktopLaunch(profile, true, opts, func() error {
		if err := host.EnsurePrivateDir(profile); err != nil {
			return err
		}
		exe, err := host.Executable()
		if err != nil {
			return err
		}
		return desktopclient.StartDetached(desktopclient.WindowHidden, func() *exec.Cmd {
			cmd := exec.Command(exe, "serve-desktop")
			cmd.Dir = profile
			cmd.Env = append(workloadChildEnv(), cage.ConfigEnv+"="+fullConfig)
			return cmd
		})
	})

}

func (s *Server) registerDesktopOwner(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token string `json:"token"`
		PID   int    `json:"pid"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if !desktopclient.EqualSecret(input.Token, s.token) || !desktopclient.ValidWindowOwner(input.PID) {
		http.Error(w, "桌面窗口身份无效", http.StatusForbidden)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		http.Error(w, "桌面入口正在退出", http.StatusConflict)
		return
	}
	if s.windowOwners == nil {
		s.windowOwners = make(map[int]bool)
	}
	s.windowOwners[input.PID] = true
	jsonReply(w, map[string]bool{"ok": true})
}

func (s *Server) watchDesktopOwners(done <-chan struct{}) {
	// The native process also supplies its PID to a newly launched gateway.
	// This covers a window killed before it can finish registering via HTTP.
	initial, _ := strconv.Atoi(os.Getenv("CAGE_DESKTOP_OWNER_PID"))
	if initial > 1 {
		s.mu.Lock()
		if s.windowOwners == nil {
			s.windowOwners = make(map[int]bool)
		}
		s.windowOwners[initial] = true
		s.mu.Unlock()
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			s.mu.Lock()
			hadOwners := len(s.windowOwners) > 0
			for pid := range s.windowOwners {
				if !host.ProcessExists(pid) {
					delete(s.windowOwners, pid)
				}
			}
			exit := hadOwners && len(s.windowOwners) == 0
			if exit {
				s.closing = true
			}
			s.mu.Unlock()
			if exit {
				s.shutdown()
				return
			}
		}
	}
}

// Inspect/stop the actual local workload before replacing the installed
// executable. The gateway release is always scoped to client connections.
func PrepareDesktopUpdate(fullConfig string, stop bool) (DesktopResult, error) {
	result, err := workloadLauncher.PrepareUpdate(fullConfig, stop)
	if err != nil || result.Status != "prepared" {
		return result, err
	}
	return workloadLauncher.PrepareEntryUpdate(desktopclient.DesktopConfigPath(fullConfig))
}
