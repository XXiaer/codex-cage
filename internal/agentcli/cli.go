package agentcli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/agentcli/command"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/controlapi"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/guestos"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

// Main is the full application's agent. Only this binary can initialize,
// inspect or start a local workload.
func Main(args []string, stdin io.Reader, stdout io.Writer) int {
	return command.Run(args, stdin, stdout, localWorkload{})
}

type localWorkload struct{}

func (localWorkload) Init(path string) (any, error) {
	if _, err := os.Stat(path); err == nil {
		if _, err := cage.Load(path); err != nil {
			return nil, &desktopclient.AgentError{Code: "config_invalid", Message: "Existing configuration is invalid. Preserve it and export diagnostics.", NextAction: "diagnostics"}
		}
		return map[string]bool{"created": false}, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := host.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	data, err := json.Marshal(cage.DefaultConfig())
	if err == nil {
		err = host.CreatePrivateFile(path, append(data, '\n'))
	}
	return map[string]bool{"created": err == nil}, err
}

func (localWorkload) Start(ctx context.Context, path string) error {
	if err := host.ConfigureWindowsRuntime(); err != nil {
		return err
	}
	return workbench.AgentStartService(ctx, path)
}

func (localWorkload) Inspect(ctx context.Context) any {
	if cage.ContainerOnly {
		return hostVirtualizationCheck(ctx, "")
	}
	return inspectHost(ctx)
}

// environmentCheck reads status. A ready environment whose gate is closed
// refuses guest connections, so it is not reported as ready (#761).
func environmentCheck(state json.RawMessage) (code, status, next string) {
	var view struct {
		Ready     bool           `json:"ready"`
		Running   bool           `json:"vm_running"`
		Update    bool           `json:"environment_update_required"`
		Job       controlapi.Job `json:"job"`
		BaseBuild *struct {
			Instance string `json:"instance"`
		} `json:"untracked_base_build"`
		NetworkError  string `json:"network_error"`
		NetworkPaused bool   `json:"network_paused"`
		NetworkOpen   *bool  `json:"network_open"`
		Safety        struct {
			Gate *struct {
				Mode string `json:"mode"`
			} `json:"gate"`
		} `json:"safety"`
	}
	_ = json.Unmarshal(state, &view)
	switch {
	case view.Job.Running:
		return "job_running", "waiting", "job " + view.Job.ID
	case view.BaseBuild != nil && view.BaseBuild.Instance == "base-building":
		return "untracked_base_build", "blocked", "environment.stop"
	case view.Job.Error != "" && view.Job.Recovery == controlapi.PackageManagerBusyRecovery:
		return "package_manager_busy", "blocked", command.JobRetryAction(view.Job.Kind)
	case view.Job.Error != "":
		return "job_failed", "blocked", "diagnostics"
	case view.Update:
		return "environment_update_required", "blocked", "environment.update"
	case !view.Running || !view.Ready:
		return "environment_not_ready", "blocked", "environment.start"
	case view.NetworkError != "":
		return "network_not_ready", "blocked", "inspect_network_policy"
	case view.NetworkPaused:
		return "network_paused", "blocked", "network.check"
	case view.Safety.Gate != nil && view.Safety.Gate.Mode == cage.GateChecking:
		return "network_checking", "waiting", "status"
	case view.NetworkOpen != nil && !*view.NetworkOpen:
		return "network_closed", "blocked", "network.check"
	}
	return "environment_ready", "ok", ""
}

// inspectHost is the same read-only probe as cage agent host.inspect. Tests
// replace it to cover every host outcome on one platform.
var inspectHost = guestos.Inspect

// hostVirtualizationCheck reports whether this machine can run the local
// Debian environment, before one is installed. It reuses host.inspect's
// preflight, so it never enables features, edits boot settings or starts a
// VM. Backends that do not run a local VM say so rather than reporting a
// host failure, and a probe that could not observe the host stays unknown.
func hostVirtualizationCheck(ctx context.Context, profile string) map[string]any {
	check := func(code, status, next, message string) map[string]any {
		return map[string]any{"code": code, "status": status, "next_action": next, "message": message, "platform": runtime.GOOS + "/" + runtime.GOARCH}
	}
	if containerenv.Configured(profile) {
		return check("host_virtualization_not_applicable", "not_applicable", "",
			"此配置使用容器运行时，不启动本机虚拟机，不检查本机硬件虚拟化。")
	}
	probe, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r := inspectHost(probe)
	switch {
	case r.WorkbenchSupport == "unsupported-host":
		return check("host_virtualization_unsupported", "blocked", "use_remote_host", r.Detail+" 本机无法运行 Debian 环境，可改为连接远程主机。")
	case r.HostCheckPassed:
		return check("host_virtualization_ready", "ok", "", r.Detail)
	case r.Undetermined:
		return check("host_virtualization_unknown", "unknown", "host.inspect",
			r.Detail+" 当前上下文无法确认本机虚拟化，这不是主机不支持的结论；请在宿主普通终端运行 cage agent host.inspect 复核。")
	default:
		detail := r.Detail
		if detail == "" {
			detail = "本机虚拟化检查未通过。"
		}
		return check("host_virtualization_unavailable", "blocked", "fix_host_virtualization",
			detail+"\nCage 不会修改系统功能或启动设置；按上述说明由用户或管理员处理并重启后，重新运行 cage agent doctor。")
	}
}

func (localWorkload) Doctor(ctx context.Context, path string) map[string]any {
	result := map[string]any{"note": "Read-only snapshot. No repairs were applied; missing services were not started."}
	checks := []map[string]any{}
	add := func(code, status, next string) {
		checks = append(checks, map[string]any{"code": code, "status": status, "next_action": next})
	}
	_, err := os.Stat(path)
	configMissing := os.IsNotExist(err)
	if configMissing {
		add("config_missing", "blocked", "init")
	} else if _, err := cage.Load(path); err != nil {
		add("config_invalid", "blocked", "diagnostics")
	} else {
		add("config_valid", "ok", "")
	}
	profile := filepath.Dir(path)
	if !containerenv.Configured(profile) {
		switch err := cage.ValidateProfileLimaSocketPaths(profile); {
		case errors.Is(err, cage.ErrLimaSocketPathTooLong):
			checks = append(checks, map[string]any{"code": "lima_socket_path_too_long", "status": "blocked", "next_action": "use_shorter_local_config_or_storage_path", "message": err.Error()})
		case err != nil:
			checks = append(checks, map[string]any{"code": "lima_home_unavailable", "status": "blocked", "next_action": "diagnostics", "message": err.Error()})
		default:
			add("lima_socket_path", "ok", "")
		}
	}
	checks = append(checks, hostVirtualizationCheck(ctx, profile))
	for _, name := range []string{"account.json", "proxy/sources.json"} {
		if err := host.CheckPrivateFile(filepath.Join(profile, filepath.FromSlash(name))); err != nil && !os.IsNotExist(err) {
			add("private_file_permissions", "blocked", "repair_profile_permissions")
		}
	}
	data, err := desktopclient.AgentCall(ctx, path, "account.status", nil)
	if err != nil {
		code, next := "service_unavailable", "service.start"
		var ae *desktopclient.AgentError
		if errors.As(err, &ae) {
			code, next = ae.Code, ae.NextAction
		}
		if code == "service_unavailable" && configMissing {
			// service.start cannot load a configuration that init has not
			// created yet.
			next = "init"
		}
		add(code, "blocked", next)
		if _, err := os.Lstat(filepath.Join(profile, "account.json")); code == "service_unavailable" && os.IsNotExist(err) {
			add("account_missing", "blocked", "account.create")
		}
	} else {
		var account struct {
			Exists   bool `json:"exists"`
			Unlocked bool `json:"unlocked"`
		}
		_ = json.Unmarshal(data, &account)
		if !account.Exists {
			add("account_missing", "blocked", "account.create")
		} else if !account.Unlocked {
			add("account_locked", "blocked", "account.unlock")
		} else {
			add("account_unlocked", "ok", "")
			if proxy, e := desktopclient.AgentCall(ctx, path, "proxy.status", nil); e == nil {
				result["proxy"] = proxy
				var view struct {
					Active        bool   `json:"active"`
					Running       bool   `json:"running"`
					State         string `json:"state"`
					RouteError    string `json:"route_error"`
					CoreAvailable *bool  `json:"core_available"`
					Sources       []any  `json:"sources"`
				}
				_ = json.Unmarshal(proxy, &view)
				if view.CoreAvailable != nil && !*view.CoreAvailable {
					// proxy.core_error names the expected location.
					add("proxy_core_missing", "blocked", "reinstall")
				}
				switch {
				case len(view.Sources) == 0:
					add("proxy_missing", "blocked", "proxy.import")
				case view.State == "unapplied" && view.RouteError == "":
					// Reapply the saved route. Selecting just its exit drops the relay hops.
					add("proxy_unapplied", "blocked", "proxy.restart")
				case !view.Active:
					add("proxy_unapplied", "blocked", "proxy.select")
				case !view.Running:
					add("proxy_stopped", "blocked", "proxy.restart")
				default:
					add("proxy_running", "ok", "")
				}
			} else {
				add("proxy_status_unavailable", "blocked", "diagnostics")
			}
			if state, e := desktopclient.AgentCall(ctx, path, "status", nil); e == nil {
				result["environment"] = state
				add(environmentCheck(state))
			} else {
				add("environment_status_unavailable", "blocked", "diagnostics")
			}
		}
	}
	result["checks"] = checks
	return result
}
