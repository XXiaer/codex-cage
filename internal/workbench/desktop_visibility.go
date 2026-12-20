package workbench

import (
	"context"
	_ "embed"
	"strconv"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

//go:embed linux-desktop-visibility.py
var linuxDesktopVisibility string

// A controller owns all computer viewers and the paired phone's display lease.
// Serialize guest changes so a late hide completes before a new viewer resumes.
type displayViewDemand struct {
	mu           sync.Mutex
	op           sync.Mutex
	viewers      int
	idle         *time.Timer
	known, shown bool // guarded by op
}

func (d *displayViewDemand) apply(update func(bool) error) error {
	d.op.Lock()
	defer d.op.Unlock()
	d.mu.Lock()
	show := d.viewers > 0
	d.mu.Unlock()
	if d.known && d.shown == show {
		return nil
	}
	if err := update(show); err != nil {
		d.known = false
		return err
	}
	d.known, d.shown = true, show
	return nil
}

func (d *displayViewDemand) background(update func(bool) error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.viewers != 0 {
		return
	}
	if d.idle != nil {
		d.idle.Stop()
	}
	d.idle = time.AfterFunc(500*time.Millisecond, func() { _ = d.apply(update) })
}

func (d *displayViewDemand) acquire(update func(bool) error) (func(), error) {
	d.mu.Lock()
	d.viewers++
	if d.idle != nil {
		d.idle.Stop()
		d.idle = nil
	}
	d.mu.Unlock()
	var once sync.Once
	release := func() { once.Do(func() { d.mu.Lock(); d.viewers--; d.mu.Unlock(); d.background(update) }) }
	if err := d.apply(update); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func (d *displayViewDemand) reset() {
	d.op.Lock()
	d.known = false
	d.op.Unlock()
}

func (s *Server) updateDesktopVisibility(show bool) error {
	// The guest uses a dedicated virtual X display.
	if !s.vmRunning() {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 5*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	script := "/usr/bin/python3 - " + strconv.FormatBool(show) + " <<'CAGE_DESKTOP_VISIBILITY'\n" + linuxDesktopVisibility + "\nCAGE_DESKTOP_VISIBILITY\n"
	_, err := s.guestQuick(ctx, script)
	if err != nil && ctx.Err() == nil {
		_ = diagnostics.New(s.profile).Record("warn", "desktop-visibility", "应用窗口显示状态未能同步："+err.Error())
	}
	return err
}

func (s *Server) acquireDesktopView() (func(), error) {
	return s.desktopViews.acquire(s.changeDesktopVisibility)
}

func (s *Server) changeDesktopVisibility(show bool) error {
	if s.desktopDisplayUpdate != nil {
		return s.desktopDisplayUpdate(show)
	}
	return s.updateDesktopVisibility(show)
}

func (s *Server) changeBrowserVisibility(show bool) error {
	s.mu.Lock()
	ready, token := s.ready, s.credentials.Token
	s.mu.Unlock()
	if !ready {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 5*time.Second)
	defer cancel()
	_, err := s.guestAPI(ctx, token, "POST", "/visibility", []byte(`{"visible":`+strconv.FormatBool(show)+`}`))
	return err
}

// Independent Firefox displays can outlive the controller. Rediscover them
// from the catalog and use the same last-viewer rule as the main display.
type accountBrowserView struct {
	displayViewDemand
	generation  int       // guarded by mu
	hiddenSince time.Time // guarded by op
}

func (s *Server) accountBrowserView(id string) *accountBrowserView {
	value, _ := s.accountBrowserViews.LoadOrStore(id, &accountBrowserView{})
	return value.(*accountBrowserView)
}

func (s *Server) observeAccountBrowser(id string, generation int) {
	v := s.accountBrowserView(id)
	v.mu.Lock()
	changed := v.generation != generation
	v.generation = generation
	v.mu.Unlock()
	if changed {
		v.reset()
		v.background(s.accountVisibility(id, v))
	}
}

func (s *Server) acquireAccountBrowser(id string) (func(), error) {
	v := s.accountBrowserView(id)
	return v.acquire(s.accountVisibility(id, v))
}

func (s *Server) accountVisibility(id string, v *accountBrowserView) func(bool) error {
	return func(show bool) error {
		err := s.changeAccountBrowserVisibility(id, show)
		if err == nil && !show {
			v.hiddenSince = time.Now()
		}
		return err
	}
}

func (s *Server) changeAccountBrowserVisibility(id string, show bool) error {
	if s.accountBrowserUpdate != nil {
		return s.accountBrowserUpdate(id, show)
	}
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 5*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// This directory exists only for the lifetime of the systemd unit.
	// Firefox embedded in Desktop shares its display and is not eligible.
	run := "/run/desktop-" + id
	script := "test -f " + run + "/browser-only || exit 0\n"
	if show {
		script += "test -f " + run + "/hidden-windows.json || exit 0\n"
	}
	script += "exec /usr/bin/python3 -I - " + strconv.FormatBool(show) + " " + run + " <<'PY'\n" + linuxDesktopVisibility + "\nPY\n"
	_, err := s.guestQuick(ctx, script)
	return err
}

// Claim one opportunity per idle period. Never wait for a transition or
// hold either lock across the guest command.
func (v *accountBrowserView) takeIdle(now time.Time) bool {
	if !v.op.TryLock() {
		return false
	}
	defer v.op.Unlock()
	if !v.known || v.shown || v.hiddenSince.IsZero() || now.Sub(v.hiddenSince) < 2*time.Minute {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.viewers != 0 {
		return false
	}
	v.hiddenSince = time.Time{}
	return true
}

// Use the existing resource observation, at most one account per round.
// The optional cgroup v2 hint targets cold cache without requesting swap.
// Containers without delegated reclaim and older kernels can decline it.
func (s *Server) trimIdleBrowser(parent context.Context) {
	var checked bool
	s.accountBrowserViews.Range(func(key, value any) bool {
		if !checked {
			status, err := cage.ReadResourceStatus(s.instanceDir())
			if err != nil || !(status.HostPressure || (status.Pressure && time.Since(status.ObservedAt) <= 10*time.Second)) {
				return false
			}
			checked = true
		}
		id := key.(string)
		if !validClaudeID(id) || !value.(*accountBrowserView).takeIdle(time.Now()) {
			return true
		}
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		_, _ = s.guestQuick(ctx, idleBrowserReclaim(id))
		return false
	})
}

func idleBrowserReclaim(id string) string {
	return `run=/run/desktop-` + id + `
group=/sys/fs/cgroup/system.slice/desktop-` + id + `.service
test -f "$run/browser-only" && test -f "$run/hidden-windows.json" && test -f "$group/memory.reclaim" || exit 0
awk '$1=="file" {f=$2} $1=="shmem" {s=$2} END {exit !(f-s >= 33554432)}' "$group/memory.stat" || exit 0
printf '32M swappiness=0\n' | sudo -n /usr/bin/tee "$group/memory.reclaim" >/dev/null`
}
