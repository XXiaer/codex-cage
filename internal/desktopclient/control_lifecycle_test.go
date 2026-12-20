package desktopclient

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A launcher that starts a replacement while a handed-off service exits keeps
// the profile lock. The timeout must name that, not report a stuck service.
func TestHandedOffControllerExitTimeoutNamesReplacement(t *testing.T) {
	previous := controllerExitPolls
	controllerExitPolls = 2
	defer func() { controllerExitPolls = previous }()
	for _, kind := range []string{"replacement", "same"} {
		t.Run(kind, func(t *testing.T) {
			profile := t.TempDir()
			lock, err := OpenControllerLock(profile, os.O_CREATE|os.O_RDWR)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := LockController(lock); err != nil {
				t.Fatal(err)
			}
			defer UnlockController(lock)
			old := ControlFile{Port: 40000, Token: RandomToken(), PID: 4242}
			current := old
			if kind == "replacement" {
				current = ControlFile{Port: 40001, Token: RandomToken(), PID: 4343}
			}
			if err := WritePrivate(filepath.Join(profile, "control.json"), current); err != nil {
				t.Fatal(err)
			}
			c := &Controller{Profile: profile, Record: old, Launch: LaunchResponse{DesktopGateway: true}}
			err = c.WaitForExit()
			if err == nil {
				t.Fatal("held lock reported as released")
			}
			replaced := strings.Contains(err.Error(), "又启动了新的桌面连接服务（进程 4343，原进程 4242）")
			if (kind == "replacement") != replaced || !strings.Contains(err.Error(), "桌面连接服务") {
				t.Fatalf("exit timeout does not identify the service state: %v", err)
			}
		})
	}
}
