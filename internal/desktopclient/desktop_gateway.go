package desktopclient

import (
	"context"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/remotehost"
)

// The shell owns connection views. The local controller owns its workload,
// the original configuration and the stop/handoff decision.
type DesktopLocalController interface {
	Status(context.Context) (DesktopLocalStatus, error)
	Connect(context.Context) (*remotehost.Session, error)
	Attach(context.Context, string) (*remotehost.Session, error)
	Release(context.Context, DesktopLocalStatus, bool) error
	ReleaseOwnedIdle(context.Context, DesktopLocalStatus) (bool, error)
}

type DesktopLocalStatus struct {
	Available      bool   `json:"available"`
	Known          bool   `json:"known"`
	ServiceRunning bool   `json:"service_running"`
	Running        bool   `json:"running"`
	Busy           bool   `json:"busy"`
	LiveTerminals  int    `json:"live_terminals"`
	ControllerID   string `json:"controller_id,omitempty"`
	Message        string `json:"message,omitempty"`
}

var (
	ErrDesktopLocalLocked = errors.New("请先切回本机解锁账户，再停止本机环境")
	ErrViewChanged        = errors.New("工作环境已切换，请刷新后重试")
	errCandidateChanged   = errors.New("候选连接已取消或发生变化，请重新选择")
)

// One target per connection generation. An SSH candidate has its own manager,
// so opening a second host never closes or reroutes the current workbench.
type DesktopTarget struct {
	Id, Mode  string
	Remote    *remotehost.Manager
	Ctx       context.Context
	Cancel    context.CancelFunc
	mu        sync.Mutex
	Session   *remotehost.Session
	localErr  error
	localDone chan struct{}
}

func (t *DesktopTarget) state() remotehost.ConnectionState {
	if t.Remote != nil {
		return t.Remote.Snapshot()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	state := remotehost.ConnectionState{State: "connecting", ConnectionID: t.Id, Phase: "local_connect", Message: "正在连接本机工作台"}
	switch {
	case t.localErr != nil:
		state.State, state.Phase, state.ErrorCode, state.Message = "failed", "", "local_unavailable", t.localErr.Error()
	case t.Session != nil && t.Session.Context.Err() == nil:
		manifest := t.Session.Manifest
		state.State, state.Phase, state.Message = "connected", "", "已连接本机环境"
		state.InstanceID, state.Manifest = manifest.InstanceID, &manifest
	case t.Session != nil || t.Ctx.Err() != nil:
		state.State, state.Phase, state.ErrorCode, state.Message = "failed", "", "connection_lost", "本机工作台连接已断开，请重新连接"
	}
	return state
}

func (t *DesktopTarget) acquire() (*remotehost.Session, error) {
	if t.Remote != nil {
		return t.Remote.Acquire(t.Id)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Session == nil || t.Ctx.Err() != nil || t.Session.Context.Err() != nil {
		return nil, errors.New("本机工作台尚未连接")
	}
	return t.Session, nil
}

func (t *DesktopTarget) Close() {
	if t == nil {
		return
	}
	t.Cancel()
	if t.Remote != nil {
		_ = t.Remote.Close()
		return
	}
	if t.localDone != nil {
		<-t.localDone
	}
	t.mu.Lock()
	s := t.Session
	t.mu.Unlock()
	if s != nil {
		_ = s.Close()
	}
}

func (t *DesktopTarget) candidate() *DesktopCandidate {
	if t == nil {
		return nil
	}
	return &DesktopCandidate{ID: t.Id, Mode: t.Mode, Connection: t.state()}
}

type DesktopGateway struct {
	// A slow stop can serialize selection changes, but status and requests for
	// the current workbench must remain available while it finishes.
	change          sync.Mutex
	Mu              sync.RWMutex
	store           *remotehost.Store
	local           DesktopLocalController
	Generation      string
	windowOnly      bool
	Active, Pending *DesktopTarget
	closed          bool
	departing       bool
}

const DesktopWindowOnlyEnv = "CAGE_DESKTOP_WINDOW_ONLY"

func NewDesktopGateway(profile string, local DesktopLocalController) *Gateway {
	g := NewGateway(profile)
	g.Desktop = &DesktopGateway{local: local, store: g.Store, Generation: RandomToken(), windowOnly: os.Getenv(DesktopWindowOnlyEnv) == "1"}
	return g
}

func (d *DesktopGateway) Context() ClientContext {
	d.Mu.RLock()
	generation, active, pending := d.Generation, d.Active, d.Pending
	d.Mu.RUnlock()
	c := ClientContext{DesktopGateway: true, WindowOnly: d.windowOnly, Mode: "none", ConnectionID: generation, ClientPlatform: runtime.GOOS, State: remotehost.ConnectionState{State: "disconnected"}, Candidate: pending.candidate()}
	if active == nil {
		return c
	}
	c.Mode, c.State = active.Mode, active.state()
	c.HostID, c.InstanceID = c.State.HostID, c.State.InstanceID
	if active.Mode == "local" {
		c.Name, c.ServerPlatform = "本机环境", runtime.GOOS
	} else {
		c.ServerPlatform = "linux"
		if p, err := d.store.Get(c.HostID); err == nil {
			c.Name = p.Name
			c.ServerPlatform = p.Platform
			if p.HostKey != nil {
				c.HostFingerprint = p.HostKey.Fingerprint
			}
		}
	}
	if c.State.Manifest != nil {
		c.ServerPlatform = c.State.Manifest.Platform
	}
	return c
}

type SwitchRequest struct {
	ConnectionID      string `json:"connection_id"`
	CandidateID       string `json:"candidate_id,omitempty"`
	Mode              string `json:"mode,omitempty"`
	HostID            string `json:"host_id,omitempty"`
	Deploy            bool   `json:"deploy,omitempty"`
	Passphrase        string `json:"passphrase,omitempty"`
	LocalAction       string `json:"local_action,omitempty"`
	LocalControllerID string `json:"local_controller_id,omitempty"`
}

func (d *DesktopGateway) checkGeneration(id string) error {
	d.Mu.RLock()
	defer d.Mu.RUnlock()
	if d.closed || id == "" || id != d.Generation {
		return ErrViewChanged
	}
	return nil
}

// The selected route stays available throughout the candidate handshake.
func (d *DesktopGateway) Prepare(in SwitchRequest) (*DesktopCandidate, error) {
	d.change.Lock()
	defer d.change.Unlock()
	if err := d.checkGeneration(in.ConnectionID); err != nil {
		return nil, err
	}
	if d.Pending != nil {
		return nil, errors.New("请先取消当前候选连接")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &DesktopTarget{Mode: in.Mode, Ctx: ctx, Cancel: cancel}
	switch in.Mode {
	case "remote":
		t.Remote = remotehost.NewManager(d.store)
		secret := []byte(in.Passphrase)
		st, err := t.Remote.Connect(in.HostID, remotehost.ConnectSecrets{Passphrase: secret, Deploy: in.Deploy})
		clear(secret)
		if err != nil {
			t.Close()
			return nil, err
		}
		t.Id = st.ConnectionID
	case "local":
		if d.Active != nil && d.Active.Mode == "local" && d.Active.state().State == "connected" {
			t.Close()
			return nil, errors.New("已连接当前本机工作台")
		}
		t.Id = RandomToken()
		if d.local == nil {
			t.Close()
			return nil, errors.New("本机运行组件不可用")
		}
		t.localDone = make(chan struct{})
		go func() {
			defer close(t.localDone)
			var session *remotehost.Session
			var err error
			if in.LocalControllerID != "" {
				session, err = d.local.Attach(ctx, in.LocalControllerID)
			} else {
				session, err = d.local.Connect(ctx)
			}
			t.mu.Lock()
			t.Session, t.localErr = session, err
			t.mu.Unlock()
		}()
	default:
		t.Close()
		return nil, errors.New("请选择本机或远程主机")
	}
	d.Mu.Lock()
	d.Pending = t
	d.Mu.Unlock()
	return t.candidate(), nil
}

func (d *DesktopGateway) matchesCandidate(in SwitchRequest) (*DesktopTarget, error) {
	if err := d.checkGeneration(in.ConnectionID); err != nil {
		return nil, err
	}
	if d.Pending == nil || in.CandidateID == "" || in.CandidateID != d.Pending.Id {
		return nil, errCandidateChanged
	}
	return d.Pending, nil
}

func (d *DesktopGateway) CancelCandidate(in SwitchRequest) error {
	d.change.Lock()
	defer d.change.Unlock()
	t, err := d.matchesCandidate(in)
	if err != nil {
		return err
	}
	d.Mu.Lock()
	d.Pending = nil
	d.Mu.Unlock()
	d.discard(t)
	return nil
}

// A cancelled local candidate may have started an idle controller. Its owner
// can release that exact fresh process after rechecking its private launch ID.
func (d *DesktopGateway) discard(t *DesktopTarget) {
	t.Close()
	if t == nil || t.Mode != "local" || t.Session == nil {
		return
	}
	if owner, ok := d.local.(interface {
		ReleaseUnused(context.Context, *remotehost.Session) error
	}); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := owner.ReleaseUnused(ctx, t.Session); err != nil {
			diagnostics.Log("warn", "controller", "取消本机候选后未能确认空闲服务已释放")
		}
	}
}

func (d *DesktopGateway) stopLocal(ctx context.Context, expected string) error {
	if d.local == nil || expected == "" {
		return errors.New("无法确认本机后台身份，请刷新本机状态")
	}
	st, err := d.local.Status(ctx)
	if err != nil {
		return err
	}
	if !st.Known || st.ControllerID != expected {
		return errors.New("本机后台已变化，请刷新状态后再停止")
	}
	return d.local.Release(ctx, st, true)
}

func (d *DesktopGateway) stopLocalCard(ctx context.Context, in SwitchRequest) error {
	d.change.Lock()
	defer d.change.Unlock()
	if err := d.checkGeneration(in.ConnectionID); err != nil {
		return err
	}
	selected := d.Active != nil && d.Active.Mode == "local"
	if selected {
		resume := d.freezeView()
		defer resume()
	}
	if err := d.stopLocal(ctx, in.LocalControllerID); err != nil {
		return err
	}
	if selected {
		d.clearSelection()
	}
	return nil
}

func suspendLocalView(ctx context.Context, t *DesktopTarget) error {
	session, err := t.acquire()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, session.Origin+"/api/account/suspend", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	req.Header.Set("Origin", session.Origin)
	req.Header.Set("Content-Type", "application/json")
	response, err := session.Client.Do(req)
	if err != nil {
		return errors.New("未能锁定本机会话，请重新连接本机工作台")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusLocked {
		return errors.New("本机工作台未确认账户锁定")
	}
	return nil
}

func (d *DesktopGateway) LeaveLocal(ctx context.Context, in SwitchRequest, old *DesktopTarget) error {
	switch in.LocalAction {
	case "stop":
		return d.stopLocal(ctx, in.LocalControllerID)
	case "keep":
		if old != nil && old.Mode == "local" {
			return suspendLocalView(ctx, old)
		}
		return nil
	case "", "auto":
		if d.local == nil {
			return nil
		}
		st, err := d.local.Status(ctx)
		if err != nil || !st.Known || st.Running || st.Busy || st.LiveTerminals > 0 {
			return errors.New("本机环境可能仍有任务，请选择保留运行或停止本机")
		}
		if !st.ServiceRunning {
			return nil
		}
		released, err := d.local.ReleaseOwnedIdle(ctx, st)
		if err != nil {
			return err
		}
		if !released && old != nil && old.Mode == "local" && old.state().State == "connected" {
			return suspendLocalView(ctx, old)
		}
		return nil
	default:
		return errors.New("本机处理方式无效")
	}
}

func (d *DesktopGateway) Commit(ctx context.Context, in SwitchRequest) error {
	d.change.Lock()
	defer d.change.Unlock()
	t, err := d.matchesCandidate(in)
	if err != nil {
		return err
	}
	if _, err = t.acquire(); err != nil {
		return errors.New("候选工作台尚未连接，当前工作台已保留")
	}
	old := d.Active
	if old != nil && old.Mode == "local" {
		resume := d.freezeView()
		defer resume()
	}
	if t.Mode == "remote" {
		if err = d.LeaveLocal(ctx, in, old); err != nil {
			return err
		}
	}
	if _, err = t.acquire(); err != nil {
		return errors.New("候选工作台连接已中断，请重新连接")
	}
	d.Mu.Lock()
	d.Generation, d.Active, d.Pending = t.Id, t, nil
	d.Mu.Unlock()
	old.Close()
	return nil
}

// While a confirmed switch releases or suspends the old controller, another
// window must not start new work through that view. A failed commit reopens
// admission to the same generation.
func (d *DesktopGateway) freezeView() func() {
	d.Mu.Lock()
	d.departing = true
	d.Mu.Unlock()
	return func() {
		d.Mu.Lock()
		d.departing = false
		d.Mu.Unlock()
	}
}

func (d *DesktopGateway) Disconnect(ctx context.Context, in SwitchRequest) error {
	d.change.Lock()
	defer d.change.Unlock()
	if err := d.checkGeneration(in.ConnectionID); err != nil {
		return err
	}
	resume := d.freezeView()
	defer resume()
	if t := d.Active; t != nil && t.Mode == "local" && t.state().State == "connected" {
		if err := suspendLocalView(ctx, t); err != nil {
			return err
		}
	}
	d.clearSelection()
	return nil
}

// Called with change locked. Invalidate before closing transports so stale
// callbacks cannot submit commands to a newly chosen target.
func (d *DesktopGateway) clearSelection() {
	d.Mu.Lock()
	old, pending := d.Active, d.Pending
	d.Active, d.Pending, d.Generation = nil, nil, RandomToken()
	d.Mu.Unlock()
	d.discard(old)
	d.discard(pending)
}

func (d *DesktopGateway) acquire(id string) (*remotehost.Session, bool, error) {
	d.Mu.RLock()
	defer d.Mu.RUnlock()
	if d.closed || d.Active == nil {
		return nil, false, ErrViewChanged
	}
	if d.departing || id == "" || id != d.Generation {
		return nil, d.Active.Mode == "remote", ErrViewChanged
	}
	session, err := d.Active.acquire()
	return session, d.Active.Mode == "remote", err
}

func (d *DesktopGateway) Close() {
	d.change.Lock()
	defer d.change.Unlock()
	if d.closed {
		return
	}
	d.Mu.Lock()
	d.closed = true
	d.Mu.Unlock()
	localActive := d.Active != nil && d.Active.Mode == "local"
	if t := d.Active; t != nil && t.Mode == "local" && t.state().State == "connected" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = suspendLocalView(ctx, t)
		cancel()
	}
	d.clearSelection()
	if localActive && d.local != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		st, err := d.local.Status(ctx)
		if err == nil && st.Known && st.ServiceRunning && !st.Busy && !st.Running && st.LiveTerminals == 0 {
			if relErr := d.local.Release(ctx, st, false); relErr != nil {
				diagnostics.Log("warn", "desktop-gateway", "idle local controller release on close skipped: "+relErr.Error())
			}
		}
		cancel()
	}
}

func (d *DesktopGateway) handle(path string, w http.ResponseWriter, r *http.Request) bool {
	if path == "trusted-login" {
		d.trustedLogin(w, r)
		return true
	}
	if path == "local-status" && r.Method == http.MethodGet {
		if d.local == nil {
			JSONReply(w, DesktopLocalStatus{Known: true})
			return true
		}
		st, err := d.local.Status(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return true
		}
		JSONReply(w, st)
		return true
	}
	switch path {
	case "candidate", "commit", "cancel", "disconnect", "local-stop":
	case "local", "connect":
		http.Error(w, "请通过候选连接选择工作环境", http.StatusConflict)
		return true
	default:
		return false
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return true
	}
	var in SwitchRequest
	if !ReadJSON(w, r, &in) {
		return true
	}
	var err error
	switch path {
	case "candidate":
		var c *DesktopCandidate
		c, err = d.Prepare(in)
		if err == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			JSONReply(w, c)
			return true
		}
	case "commit":
		err = d.Commit(r.Context(), in)
	case "cancel":
		err = d.CancelCandidate(in)
	case "disconnect":
		err = d.Disconnect(r.Context(), in)
	case "local-stop":
		err = d.stopLocalCard(r.Context(), in)
	}
	if err != nil {
		code := http.StatusConflict
		if errors.Is(err, ErrDesktopLocalLocked) {
			code = http.StatusLocked
		}
		http.Error(w, err.Error(), code)
		return true
	}
	JSONReply(w, d.Context())
	return true
}
