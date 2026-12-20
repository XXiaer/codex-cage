package desktopclient

import (
	"errors"
	"net/http"
	"path/filepath"
)

// ReleaseEntry drops this computer's connections. The server closes its own
// sessions on handoff and leaves the selected remote workload running.
func (c *Controller) ReleaseEntry() error {
	if !c.Launch.DesktopGateway && !c.Launch.ClientOnly {
		return errors.New("无法核对桌面连接服务身份")
	}
	status, err := c.Call("POST", "/api/handoff", map[string]string{"token": c.Record.Token}, nil)
	if err != nil || status != http.StatusOK {
		return errors.New("桌面连接服务未能退出")
	}
	return c.WaitForExit()
}

// PrepareEntryUpdate releases the desktop gateway only after the workload
// launcher has already checked the local environment.
func (l Launcher) PrepareEntryUpdate(configPath string) (DesktopResult, error) {
	profile := filepath.Dir(configPath)
	c, err := ConnectController(profile)
	if errors.Is(err, ErrControllerUnavailable) {
		// Absence and an unresponsive but locked gateway are different.
		return l.prepareUpdate(configPath, false, true)
	}
	if err != nil {
		return DesktopResult{}, err
	}
	defer c.Close()
	if !l.accepts(c, true) {
		return DesktopResult{}, errors.New("无法核对桌面连接服务身份")
	}
	if err = c.ReleaseEntry(); err != nil {
		return DesktopResult{}, err
	}
	return DesktopResult{Status: "prepared"}, nil
}
