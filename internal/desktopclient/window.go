package desktopclient

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func ValidWindowOwner(pid int) bool {
	return pid > 1 && pid <= 1<<31-1 && host.ProcessExists(pid)
}

// DesktopLaunch limits window credentials to a local native launch. Keep
// plain browser launches and workload controllers on ordinary tickets.
func (l Launcher) DesktopLaunch(profile string, gateway bool, options DesktopOptions, start func() error) (DesktopResult, error) {
	if !gateway && !l.clientOnly {
		return l.launch(profile, gateway, options, start)
	}
	owner := 0
	if value := os.Getenv("CAGE_DESKTOP_OWNER_PID"); value != "" {
		var err error
		if owner, err = strconv.Atoi(value); err != nil || owner < 2 {
			return DesktopResult{}, errors.New("桌面窗口进程标识无效")
		}
	}
	result, err := l.launch(profile, gateway, options, start)
	if err != nil || owner == 0 || result.URL == "" {
		return result, err
	}
	c, err := ConnectController(profile)
	if err != nil {
		return DesktopResult{}, err
	}
	defer c.Close()
	if !l.accepts(c, gateway) || c.Launch.Controller.PID != result.Controller.PID || c.Launch.Controller.Build != result.Controller.Build {
		return DesktopResult{}, errors.New("桌面连接服务身份不匹配")
	}
	if gateway {
		code, err := c.Call("POST", "/api/desktop-owner", map[string]any{"token": c.Record.Token, "pid": owner}, nil)
		if err != nil || code != http.StatusOK {
			return DesktopResult{}, errors.New("无法关联桌面窗口和连接服务")
		}
	}
	if result.Status != "ready" {
		// Older entries reject the unknown trusted_view field.
		return result, nil
	}
	// Only the native window that owns this entry receives the trusted-view
	// proof. `cage desktop` without a window opens a browser and stays untrusted.
	var launch LaunchResponse
	input := map[string]any{"token": c.Record.Token, "trusted_view": true}
	if l.clientOnly {
		// Closing a client window leaves the listener running. Verify the
		// owner in the same request that issues the one-use ticket.
		input["owner_pid"] = owner
	}
	code, err := c.Call("POST", "/api/launch", input, &launch)
	if err != nil || code != http.StatusOK || launch.Controller.PID != result.Controller.PID {
		return DesktopResult{}, errors.New("无法为桌面窗口建立本机会话")
	}
	if u, err := url.Parse(launch.URL); err != nil || u.Scheme+"://"+u.Host != c.Origin || u.User != nil || u.Fragment == "" {
		return DesktopResult{}, errors.New("桌面连接服务返回了无效入口")
	}
	result.URL = launch.URL
	return result, nil
}
