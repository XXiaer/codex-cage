//go:build !windows

package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

func TestStartRepairsInterruptedGuestBeforeCheckingRestartedProxy(t *testing.T) {
	t.Setenv("TMPDIR", "/tmp")
	s := transferMountServer(t, true, "current")
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	physical, validate, start := physicalProxyInterface, validateProxyCore, startProxyCore
	t.Cleanup(func() { physicalProxyInterface, validateProxyCore, startProxyCore = physical, validate, start })
	physicalProxyInterface = func(context.Context) (string, error) { return "test-uplink", nil }
	validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	startProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
	home := t.TempDir()
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if strings.Contains(command, "/etc/workbench/components.updating") {
			return `printf '{"token":"guest-token"}\nvnc-secret\nnull\nupdating\n'`
		}
		return ":"
	})
	// Stop at the repair command. A failed repair must still leave the
	// guest offline, even though the proxy has restarted successfully.
	s.exe = filepath.Join(home, "controller")
	marker := filepath.Join(home, "repair-attempted")
	if err := os.WriteFile(s.exe, []byte("#!/bin/sh\n[ \"$1\" = vm-start ] && touch "+shellescape.Quote(marker)+"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	err = s.startEnvironment(false)
	if _, statErr := os.Stat(marker); statErr != nil || err == nil || gate.Status().Mode != cage.GateClosed {
		t.Fatalf("repair not reached or failed open: marker=%v err=%v gate=%s", statErr, err, gate.Status().Mode)
	}
}

func TestComponentUpdateAfterControllerHandoff(t *testing.T) {
	t.Setenv("TMPDIR", "/tmp")
	for _, intent := range []string{"resume", "paused", "stopped", "pause-during-start"} {
		t.Run(intent, func(t *testing.T) {
			s := transferMountServer(t, true, "current")
			cfg, err := loadConfig(s.configPath)
			if err != nil {
				t.Fatal(err)
			}
			gate, err := cage.NewEgressGate(cfg)
			if err != nil {
				t.Fatal(err)
			}
			stop, err := cage.StartGateControl(s.configPath, s.instanceDir(), gate)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stop)
			s.networkPaused = intent == "paused"
			if intent == "stopped" {
				if err := s.changeProxy("stop", proxyInput{}, nil); err != nil {
					t.Fatal(err)
				}
			}
			home := t.TempDir()
			s.exe = "/usr/bin/true"
			manifest, _ := json.Marshal(cage.RequiredGuestManifest())
			mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
				if strings.Contains(command, "/etc/workbench/components.updating") {
					return "printf '%s\\n' " + shellescape.Quote("{\"token\":\"guest-token\"}\nvnc-secret\n"+string(manifest))
				}
				return ":"
			})
			installMockBrowserTransport(s, func(*http.Request) (*http.Response, error) { return okHealthResponse(), nil })
			physical, validate, start := physicalProxyInterface, validateProxyCore, startProxyCore
			t.Cleanup(func() { physicalProxyInterface, validateProxyCore, startProxyCore = physical, validate, start })
			physicalProxyInterface = func(context.Context) (string, error) { return "test-uplink", nil }
			validateProxyCore = func(context.Context, string, managedproxy.Store) error { return nil }
			starts := 0
			var checked atomic.Bool
			startProxyCore = func(_ context.Context, _ string, p managedproxy.Store) error {
				starts++
				if gate.Status().Mode != cage.GateClosed || p.Endpoint() != cfg.ProxyURL {
					t.Fatal("proxy recovery changed the route or opened the gate before checks")
				}
				if intent == "pause-during-start" {
					return s.pauseNetworkNow("pause during update")
				}
				// Observe the real safety check, then pause before external requests.
				serveDelayCore(t, s.profile, func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/delay") && gate.Status().Mode == cage.GateChecking {
						checked.Store(true)
					}
					if err := s.pauseNetworkNow("end test"); err != nil {
						t.Error(err)
					}
					w.Write([]byte(`{"delay":1}`))
				})
				return nil
			}
			err = s.synchronizeEnvironment()
			wantStarts := 1
			if intent == "paused" || intent == "stopped" {
				wantStarts = 0
			}
			if intent == "resume" {
				if !checked.Load() || !errors.Is(err, context.Canceled) {
					t.Fatalf("update did not reach network verification: checked=%v err=%v", checked.Load(), err)
				}
			} else if err != nil || checked.Load() {
				t.Fatalf("offline update: checked=%v err=%v", checked.Load(), err)
			}
			if starts != wantStarts || !s.networkPaused || !s.ready || gate.Status().Mode != cage.GateClosed {
				t.Fatalf("starts=%d paused=%v ready=%v gate=%s err=%v", starts, s.networkPaused, s.ready, gate.Status().Mode, err)
			}
		})
	}
}

func TestAttachRetriesTransientSSHWithCurrentManifest(t *testing.T) {
	s := transferMountServer(t, true, "current")
	manifest, err := json.Marshal(cage.RequiredGuestManifest())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := "{\"token\":\"guest-token\"}\nvnc-secret\n" + string(manifest)
	var attempts atomic.Int32
	home := t.TempDir()
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		if !strings.Contains(command, "/etc/workbench/components.updating") {
			return ":"
		}
		if attempts.Add(1) == 1 {
			return "exit 255"
		}
		return "printf '%s\\n' " + shellescape.Quote(snapshot)
	})
	installMockBrowserTransport(s, func(*http.Request) (*http.Response, error) { return okHealthResponse(), nil })
	if err := s.attach(); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 2 || !s.ready || s.guestUpdateRequired {
		t.Fatalf("after SSH retry: attempts=%d ready=%t update=%t", attempts.Load(), s.ready, s.guestUpdateRequired)
	}
}
