package desktopclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

// Launcher shares the authenticated startup and update protocol. Only the full
// application can probe a local workload or ask it to stop.
type Launcher struct {
	clientOnly   bool
	childEnv     func() []string
	hasWorkload  func(string) bool
	stopWorkload func(*Controller) error
}

func RemoteLauncher() Launcher {
	return Launcher{clientOnly: true, childEnv: os.Environ}
}

func WorkloadLauncher(env func() []string, busy func(string) bool, stop func(*Controller) error) Launcher {
	return Launcher{childEnv: env, hasWorkload: busy, stopWorkload: stop}
}

func (l Launcher) accepts(c *Controller, gateway bool) bool {
	return c.Launch.DesktopGateway == gateway && c.Launch.ClientOnly == l.clientOnly
}

func (l Launcher) stop(c *Controller) error {
	if c.Launch.DesktopGateway || l.clientOnly {
		return c.ReleaseEntry()
	}
	return l.stopWorkload(c)
}

type DesktopOptions struct{ CompleteUpdate, UseExisting bool }

type DesktopResult struct {
	Status     string             `json:"status"`
	URL        string             `json:"url,omitempty"`
	Message    string             `json:"message,omitempty"`
	Legacy     bool               `json:"legacy,omitempty"`
	Controller ControllerIdentity `json:"controller"`
}

type Controller struct {
	Profile, Origin string
	ConnectionID    string
	Record          ControlFile
	Launch          LaunchResponse
	HTTP            *http.Client
}

var ErrControllerUnavailable = errors.New("control service is unavailable")

const (
	// Ordinary launcher requests only read controller memory.
	controllerRequestTimeout = 5 * time.Second
	// Status and handoff probe the VM synchronously, so their budget must
	// outlast that probe.
	controllerVMRequestTimeout = vmProbeTimeout + 5*time.Second
	// Release probes once for its decision and once more before handing off.
	controllerReleaseRequestTimeout = 2*vmProbeTimeout + 5*time.Second
	// Connecting may start a controller and then wait for its first status.
	LocalBootstrapTimeout = controllerVMRequestTimeout + 12*time.Second
	// Lima can wait 190 seconds for its host agent and another 180 seconds
	// for the instance. Leave room for stop-job bookkeeping and polling.
	ControllerUpdateStopTimeout = 7 * time.Minute
)

// controllerRequestBudget extends the client timeout only for the requests
// whose handlers wait on a VM state probe.
func controllerRequestBudget(path string) time.Duration {
	switch path {
	case "/api/desktop-local/status", "/api/handoff":
		return controllerVMRequestTimeout
	case "/api/desktop-local/release":
		return controllerReleaseRequestTimeout
	}
	return 0
}

func OpenController(profile string) (*Controller, error) {
	path := filepath.Join(profile, "control.json")
	if err := host.CheckPrivateFile(path); err != nil {
		if os.IsNotExist(err) || controlRecordBusy(err) {
			return nil, ErrControllerUnavailable
		}
		return nil, err
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) || controlRecordBusy(err) {
		return nil, ErrControllerUnavailable
	}
	if err != nil {
		return nil, err
	}
	var record ControlFile
	if json.Unmarshal(b, &record) != nil || record.Port < 1024 || record.Port > 65535 || len(record.Token) != 64 || record.PID < 1 {
		return nil, errors.New("后台记录无效，请保留现有环境并检查私有配置。")
	}
	jar, _ := cookiejar.New(nil)
	c := &Controller{Profile: profile, Record: record, Origin: fmt.Sprintf("http://localhost:%d", record.Port), HTTP: &http.Client{Timeout: controllerRequestTimeout, Jar: jar, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}}
	return c, nil
}

func ConnectController(profile string) (*Controller, error) {
	if ControllerLockFree(profile) {
		return nil, ErrControllerUnavailable
	}
	c, err := OpenController(profile)
	if err != nil {
		if ControllerLockFree(profile) {
			return nil, ErrControllerUnavailable
		}
		return nil, err
	}
	record := c.Record
	status, err := c.Call("POST", "/api/launch", map[string]string{"token": record.Token}, &c.Launch)
	if err != nil {
		c.Close()
		var networkError *url.Error
		if errors.As(err, &networkError) {
			return nil, ErrControllerUnavailable
		}
		return nil, err
	}
	if status != http.StatusOK {
		c.Close()
		if status == http.StatusServiceUnavailable {
			return nil, ErrControllerUnavailable
		}
		// A dead controller can leave a record whose port or PID is now reused.
		// Only a free profile lock permits a new controller to replace that
		// record. An occupied or inaccessible lock must preserve its owner.
		if ControllerLockFree(profile) {
			return nil, ErrControllerUnavailable
		}
		if status == http.StatusUnauthorized {
			// The replacement may have published its private record while the
			// request using the previous credentials was in flight.
			if latest, err := OpenController(profile); err == nil {
				defer latest.Close()
				if latest.Record.Port != record.Port || latest.Record.PID != record.PID || latest.Record.Token != record.Token {
					return nil, ErrControllerUnavailable
				}
			}
		}
		return nil, errors.New("无法认证已有后台，未尝试终止或替换它。")
	}
	u, err := url.Parse(c.Launch.URL)
	if err != nil || u.Scheme != "http" || u.Host != fmt.Sprintf("localhost:%d", record.Port) || u.User != nil || u.Fragment == "" {
		c.Close()
		return nil, errors.New("后台返回了无效入口，未连接旧工作台。")
	}
	if c.Launch.Controller.Protocol != 0 && c.Launch.Controller.PID != record.PID {
		c.Close()
		return nil, errors.New("后台身份已变化，请重试连接。")
	}
	return c, nil
}

func (c *Controller) Close() { c.HTTP.CloseIdleConnections() }

// The private launcher record supplies the same desktop proof used by the
// local workbench. Protected requests still require a session and unlock.
func (c *Controller) SetTrustedViewCookie(origin *url.URL) {
	c.HTTP.Jar.SetCookies(origin, []*http.Cookie{{
		Name: CookieName + "_" + origin.Port() + "-desktop", Value: TrustedViewProof(c.Record.Token),
		Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
	}})
}

// Shutdown removes the record before releasing the profile lock. A new window
// can arrive in that interval; wait for retirement or a ready service without
// spawning a replacement against an occupied lock.
func WaitControllerReady(ctx context.Context, profile string) (*Controller, error) {
	for {
		c, err := ConnectController(profile)
		if !errors.Is(err, ErrControllerUnavailable) {
			return c, err
		}
		free, lockErr := ControllerLockStatus(profile)
		if lockErr != nil {
			return nil, lockErr
		}
		if free {
			return nil, ErrControllerUnavailable
		}
		select {
		case <-ctx.Done():
			return nil, errors.New("本机后台尚未退出或仍未响应，请稍后重试")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (c *Controller) Call(method, path string, input, output any) (int, error) {
	return c.CallContext(context.Background(), method, path, input, output)
}

func (c *Controller) CallContext(ctx context.Context, method, path string, input, output any) (int, error) {
	status, _, err := c.CallReason(ctx, method, path, input, output)
	return status, err
}

// callReason also returns a short plain-text refusal from a non-200 response,
// so a launcher can report which condition kept the controller running.
func (c *Controller) CallReason(ctx context.Context, method, path string, input, output any) (int, string, error) {
	var body []byte
	var err error
	if input != nil {
		body, err = json.Marshal(input)
		if err != nil {
			return 0, "", err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Origin+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Origin", c.Origin)
	req.Header.Set("Content-Type", "application/json")
	if c.ConnectionID != "" {
		req.Header.Set(ConnectionHeader, c.ConnectionID)
	}
	client := c.HTTP
	if budget := controllerRequestBudget(path); client.Timeout != 0 && client.Timeout < budget {
		longer := *client
		longer.Timeout = budget
		client = &longer
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, refusalText(res.Body), nil
	}
	if output != nil {
		if err = json.NewDecoder(io.LimitReader(res.Body, 256<<10)).Decode(output); err != nil {
			return res.StatusCode, "", errors.New("后台响应无效，未继续更新。")
		}
	}
	return res.StatusCode, "", nil
}

// refusalText keeps one bounded line of a controller's plain-text refusal.
func refusalText(body io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(body, 512))
	text := strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
	if line, _, found := strings.Cut(text, "\n"); found {
		text = strings.TrimSpace(line)
	}
	return text
}

func pendingUpdate(c *Controller) DesktopResult {
	return DesktopResult{Status: "upgrade_pending", Legacy: c.Launch.Controller.Protocol == 0, Controller: c.Launch.Controller, Message: "新版已准备好，当前后台仍在运行。请先打开现有环境保存文件，再选择“保存后停止环境并完成更新”。终端任务会结束，项目和登录状态会保留。"}
}

// Desktop never silently loads a different build's UI. Completing an update is
// an explicit user action because it stops the existing environment's work.
func (l Launcher) Desktop(configPath string, options DesktopOptions) (DesktopResult, error) {
	return l.DesktopLaunch(filepath.Dir(configPath), false, options, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), LocalBootstrapTimeout)
		defer cancel()
		c, err := l.StartController(ctx, configPath)
		if c != nil {
			c.Close()
		}
		return err
	})
}

func (l Launcher) launch(profile string, gateway bool, options DesktopOptions, start func() error) (DesktopResult, error) {
	want, err := CurrentController()
	if err != nil {
		return DesktopResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	current, err := WaitControllerReady(ctx, profile)
	if err == nil {
		defer current.Close()
		if !l.accepts(current, gateway) {
			return DesktopResult{}, errors.New("此目录已被另一种 Cage 服务使用，请核对配置路径")
		}
		if options.CompleteUpdate {
			err = l.stop(current)
			if err != nil {
				return DesktopResult{}, err
			}
		} else if want.Matches(current.Launch.Controller) && !options.UseExisting && SessionChanged(current.Launch.SessionID) && current.Launch.Controller.Protocol == ControlProtocol {
			status, handoffErr := current.Call("POST", "/api/handoff", map[string]string{"token": current.Record.Token}, nil)
			if handoffErr == nil && status == http.StatusOK {
				if err = current.WaitForExit(); err != nil {
					return DesktopResult{}, err
				}
			} else {
				return DesktopResult{Status: "ready", URL: current.Launch.URL, Controller: current.Launch.Controller}, nil
			}
		} else if want.Matches(current.Launch.Controller) || options.UseExisting {
			status := "ready"
			if !want.Matches(current.Launch.Controller) {
				status = "existing"
			}
			return DesktopResult{Status: status, URL: current.Launch.URL, Controller: current.Launch.Controller, Legacy: current.Launch.Controller.Protocol == 0}, nil
		} else {
			if current.Launch.Controller.Protocol != ControlProtocol {
				return pendingUpdate(current), nil
			}
			status, handoffErr := current.Call("POST", "/api/handoff", map[string]string{"token": current.Record.Token}, nil)
			if handoffErr != nil {
				return DesktopResult{}, handoffErr
			}
			if status != http.StatusOK {
				return pendingUpdate(current), nil
			}
			if err = current.WaitForExit(); err != nil {
				return DesktopResult{}, err
			}
		}
	} else if !errors.Is(err, ErrControllerUnavailable) {
		return DesktopResult{}, err
	}
	if err = start(); err != nil {
		return DesktopResult{}, err
	}
	for i := 0; i < 60; i++ {
		c, readErr := ConnectController(profile)
		if readErr == nil {
			c.Close()
			if !l.accepts(c, gateway) {
				return DesktopResult{}, errors.New("打开期间控制服务身份发生变化，请重新选择")
			}
			if want.Matches(c.Launch.Controller) {
				return DesktopResult{Status: "ready", URL: c.Launch.URL, Controller: c.Launch.Controller}, nil
			}
			return pendingUpdate(c), nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return DesktopResult{}, errors.New("工作台未能启动，请查看私有配置中的 control.log 后重试。")
}

// PrepareUpdate is shared by the explicit migration button and the installer.
// It returns only after the old service has released its profile lock.
func (l Launcher) PrepareUpdate(configPath string, stop bool) (DesktopResult, error) {
	return l.prepareUpdate(configPath, stop, false)
}

func (l Launcher) prepareUpdate(configPath string, stop, gateway bool) (DesktopResult, error) {
	// A closing controller stops accepting requests before releasing its lock.
	// Use the same bounded retirement wait as desktop startup; the lock and VM
	// checks below still decide whether replacing the application is safe.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	c, err := WaitControllerReady(ctx, filepath.Dir(configPath))
	if errors.Is(err, ErrControllerUnavailable) {
		lock, lockErr := OpenControllerLock(filepath.Dir(configPath), os.O_RDWR)
		if lockErr == nil {
			defer lock.Close()
			if LockController(lock) != nil {
				return DesktopResult{}, errors.New("后台暂时无法连接且尚未退出，请恢复连接后重试更新。")
			}
			defer UnlockController(lock)
		} else if !os.IsNotExist(lockErr) {
			return DesktopResult{}, lockErr
		}
		if !l.clientOnly && l.hasWorkload(filepath.Dir(configPath)) {
			return DesktopResult{}, errors.New("后台无法连接，但仍有环境进程。请恢复工作台连接并保存停止后再更新。")
		}
		return DesktopResult{Status: "prepared"}, nil
	}
	if err != nil {
		return DesktopResult{}, err
	}
	defer c.Close()
	if !l.accepts(c, gateway) {
		return DesktopResult{}, errors.New("此目录已被另一种 Cage 服务使用，请核对配置路径")
	}
	if stop {
		if err = l.stop(c); err != nil {
			return DesktopResult{}, err
		}
		return DesktopResult{Status: "prepared"}, nil
	}
	reason := ""
	if c.Launch.Controller.Protocol == ControlProtocol {
		// Routine status probes also hold the operation lock. Retry briefly.
		// every request still checks running jobs, terminals and VM ownership.
		// The retry window bounds conflicts only: each request keeps its own
		// VM probe budget, which a Windows guest needs in full.
		retryUntil := time.Now().Add(3 * time.Second)
		for {
			var status int
			status, reason, err = c.CallReason(context.Background(), "POST", "/api/handoff", map[string]string{"token": c.Record.Token}, nil)
			if err != nil {
				return DesktopResult{}, err
			}
			if status == http.StatusOK {
				if err = c.WaitForExit(); err != nil {
					return DesktopResult{}, err
				}
				return DesktopResult{Status: "prepared"}, nil
			}
			if status != http.StatusConflict || time.Now().After(retryUntil) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	message := "请保存文件后确认停止环境并安装更新。终端任务会结束，项目和登录状态会保留。"
	// Earlier controllers answer every refusal with this generic sentence.
	if reason != "" && reason != "请先保存工作并停止环境，再完成更新。" {
		message += "当前原因：" + reason
	}
	return DesktopResult{Status: "stop_required", Message: message}, nil
}

func (c *Controller) WaitForExit() error {
	f, err := OpenControllerLock(c.Profile, os.O_RDWR)
	if err != nil {
		return errors.New("无法确认后台已退出，未继续更新。")
	}
	defer f.Close()
	for i := 0; i < controllerExitPolls; i++ {
		if LockController(f) == nil {
			_ = UnlockController(f)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return c.exitTimeout()
}

// Number of 100 ms lock checks while a handed-off controller exits.
var controllerExitPolls = 100

// exitTimeout names the service that kept its lock. A different process in the
// record means a launcher started a replacement while this one was exiting.
func (c *Controller) exitTimeout() error {
	service := "后台"
	if c.Launch.DesktopGateway {
		service = "桌面连接服务"
	}
	if next, err := OpenController(c.Profile); err == nil && next.Record.PID != c.Record.PID {
		next.Close()
		return fmt.Errorf("%s退出期间又启动了新的%s（进程 %d，原进程 %d），通常是 Cage 窗口正在重新连接。未强制结束进程，请关闭 Cage 窗口后重试更新。", service, service, next.Record.PID, c.Record.PID)
	}
	return fmt.Errorf("%s（进程 %d）尚未退出，未强制结束进程。请稍后重试更新。", service, c.Record.PID)
}

func (l Launcher) StartController(ctx context.Context, configPath string) (*Controller, error) {
	exe, err := host.Executable()
	if err != nil {
		return nil, err
	}
	c, _, err := l.StartControllerExecutable(ctx, configPath, exe)
	return c, err
}

// started identifies the caller that actually spawned the controller. A
// desktop may release its own idle launch if connecting the window fails.
func (l Launcher) StartControllerExecutable(ctx context.Context, configPath, exe string, extraEnv ...string) (client *Controller, started bool, err error) {
	profile := filepath.Dir(configPath)
	lock, err := acquireControllerLaunch(ctx, profile)
	if err != nil {
		return nil, false, err
	}
	defer lock.Close()
	defer UnlockController(lock)
	if c, err := WaitControllerReady(ctx, profile); !errors.Is(err, ErrControllerUnavailable) {
		return c, false, err
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := StartDetached(WindowHidden, func() *exec.Cmd {
		cmd := exec.Command(exe, "log-relay", "controller")
		cmd.Dir = profile
		cmd.Env = append(l.childEnv(), host.ConfigEnv+"="+configPath)
		cmd.Env = append(cmd.Env, extraEnv...)
		return cmd
	}); err != nil {
		return nil, false, err
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if c, err := ConnectController(profile); !errors.Is(err, ErrControllerUnavailable) {
			return c, true, err
		}
		select {
		case <-ctx.Done():
			return nil, true, ctx.Err()
		case <-tick.C:
		}
	}
}

type windowVisibility bool

const (
	WindowHidden  windowVisibility = false
	WindowVisible windowVisibility = true
)

// startDetached starts a process that must outlive its caller.
// Windows first asks to leave the caller's job, which automation shells may
// close with kill-on-close; a job that forbids leaving refuses the start, so
// it is retried inside the job with the previous behaviour.
func StartDetached(visibility windowVisibility, newCommand func() *exec.Cmd) error {
	cmd := newCommand()
	cmd.SysProcAttr = detachedProcessAttributes(true, visibility)
	err := cmd.Start()
	if err != nil && breakawayRefused(err) {
		cmd = newCommand()
		cmd.SysProcAttr = detachedProcessAttributes(false, visibility)
		err = cmd.Start()
	}
	if err != nil {
		return err
	}
	return cmd.Process.Release()
}
