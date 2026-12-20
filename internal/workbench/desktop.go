package workbench

import (
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
)

type DesktopOptions = desktopclient.DesktopOptions

type DesktopResult = desktopclient.DesktopResult

var workloadLauncher = desktopclient.WorkloadLauncher(workloadChildEnv, controllerHasVM, stopAndHandoff)

func stopAndHandoff(c *desktopclient.Controller) error {
	legacy := c.Launch.Controller.Protocol == 0
	var owner legacyProcessIdentity
	var err error
	if legacy {
		owner, err = identifyLegacyController(c.Profile, c.Record)
		if err != nil {
			return err
		}
	} else if c.Launch.Controller.Protocol != desktopclient.ControlProtocol {
		return errors.New("当前后台协议不受此版本支持，已保留运行环境。请使用匹配的 Cage 版本停止环境。")
	}
	u, _ := url.Parse(c.Launch.URL)
	status, err := c.Call("POST", "/api/session", map[string]string{"token": u.Fragment}, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return errors.New("无法建立停止会话，请重试。")
	}
	var clientContext ClientContext
	contextStatus, contextErr := c.Call("GET", "/api/client/context", nil, &clientContext)
	if contextErr == nil && contextStatus == http.StatusOK && (clientContext.Mode == "remote" || clientContext.ClientOnly) {
		path := "/api/client/local"
		if clientContext.ClientOnly {
			path = "/api/client/disconnect"
		}
		status, err = c.Call("POST", path, map[string]string{"connection_id": clientContext.ConnectionID}, nil)
		if err != nil || status != http.StatusOK {
			return errors.New("无法断开本地远程连接，未继续更新")
		}
		if clientContext.ClientOnly {
			status, err = c.Call("POST", "/api/handoff", map[string]string{"token": c.Record.Token}, nil)
			if err != nil || status != http.StatusOK {
				return errors.New("本地连接服务尚未退出，请稍后重试")
			}
			return c.WaitForExit()
		}
	} else if !legacy && !c.Launch.DesktopGateway && !c.Launch.ClientOnly &&
		c.Launch.ConfigPath != "" && filepath.Dir(c.Launch.ConfigPath) == filepath.Clean(c.Profile) &&
		contextErr == nil && contextStatus == http.StatusOK && !clientContext.DesktopGateway &&
		clientContext.Mode == "local" && clientContext.ConnectionID == "local" {
		// A selection change after the context request must not send the
		// stop request to a remote workload.
		c.ConnectionID = clientContext.ConnectionID
		c.SetTrustedViewCookie(u)
	}
	var requested Job
	status, err = c.Call("POST", "/api/stop", map[string]any{}, &requested)
	if err != nil {
		return err
	}
	if status != http.StatusOK || requested.ID == "" {
		return errors.New("后台未接受停止请求，已取消本次更新。")
	}
	deadline := time.Now().Add(desktopclient.ControllerUpdateStopTimeout)
	for {
		var state struct {
			VMRunning *bool `json:"vm_running"`
			Job       Job   `json:"job"`
		}
		status, err = c.Call("GET", "/api/status", nil, &state)
		if err != nil {
			return err
		}
		if status != http.StatusOK || state.VMRunning == nil || state.Job.ID != requested.ID {
			return errors.New("停止状态发生变化，未终止后台；请确认现有任务后重试。")
		}
		if !state.Job.Running {
			if state.Job.Error != "" || *state.VMRunning {
				return errors.New("环境未能安全停止，未继续更新。请在原工作台查看停止结果。")
			}
			break
		}
		if time.Now().After(deadline) {
			return errors.New("停止环境超时，后台保持运行，请稍后重试更新。")
		}
		time.Sleep(200 * time.Millisecond)
	}
	var terminals []struct {
		Closed bool `json:"closed"`
	}
	status, err = c.Call("GET", "/api/terminals", nil, &terminals)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return errors.New("无法确认终端已停止，未继续更新。")
	}
	for _, terminal := range terminals {
		if !terminal.Closed {
			return errors.New("仍有终端运行，未继续更新。")
		}
	}
	if legacy {
		verified, err := identifyLegacyController(c.Profile, c.Record)
		if err != nil || verified != owner {
			return errors.New("旧后台进程身份已变化，未发送退出信号；请重试更新。")
		}
		var final struct {
			VMRunning *bool `json:"vm_running"`
			Job       Job   `json:"job"`
		}
		status, err = c.Call("GET", "/api/status", nil, &final)
		if err != nil || status != http.StatusOK || final.VMRunning == nil || *final.VMRunning || final.Job.ID != requested.ID || final.Job.Running || final.Job.Error != "" || controllerHasVM(c.Profile) {
			return errors.New("停止后又有环境工作，未终止旧后台；请保存停止后重试。")
		}
		if err = terminateLegacy(owner.PID); err != nil {
			return errors.New("旧后台未能退出，未替换应用。")
		}
	} else {
		status, err = c.Call("POST", "/api/handoff", map[string]string{"token": c.Record.Token}, nil)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return errors.New("后台仍在执行工作，未继续更新。请保存并停止后重试。")
		}
	}
	return c.WaitForExit()
}
