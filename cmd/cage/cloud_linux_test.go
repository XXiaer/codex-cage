package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

// The server is the Linux binary embedded in all three client packages.
// Exercise its real entry point instead of the full build in this test.
func TestCloudServerFirstDeployment(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cage")
	build := exec.Command("go", "build", "-tags", "cage_cloud", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cloud service: %v\n%s", err, out)
	}
	profile := filepath.Join(dir, "profile")
	config := filepath.Join(profile, "config.json")
	env := []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), cage.ConfigEnv + "=" + config}
	invoke := func(input string, ok bool, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, bin, args...)
		c.Env = env
		c.Stdin = strings.NewReader(input)
		out, err := c.CombinedOutput()
		if ctx.Err() != nil || ok != (err == nil) {
			t.Fatalf("cloud %s: %v\n%.500s", args, err, out)
		}
		return string(out)
	}
	invoke("", true, "version")
	if out := invoke("", true, "agent", "host.inspect"); !strings.Contains(out, "host_virtualization_not_applicable") {
		t.Errorf("unexpected virtualization hint: %s", out)
	}
	invoke("", true, "container-install-script", "services")
	invoke("", true, "init")
	before, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"serve"}, {"vm-start"}, {"setup"}, {"verify-vm-assets"}, {"desktop", "--json"}} {
		if out := invoke("", false, args...); !strings.Contains(out, "仅支持容器") {
			t.Errorf("missing runtime diagnostic for %v: %.250s", args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(profile, "state", "lima")); !os.IsNotExist(err) {
		t.Errorf("unexpected VM state: %v", err)
	}
	if after, err := os.ReadFile(config); err != nil || !bytes.Equal(before, after) {
		t.Fatal("refusing to boot must preserve config")
	}
	bad := filepath.Join(profile, "container.json")
	if err := os.WriteFile(bad, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke("", false, "serve")
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"engine":"docker","executable":"/usr/bin/docker","socket":"unix:///run/user/1000/docker.sock","image":"sha256:%s","cpus":2,"memory_bytes":4294967296}`, strings.Repeat("a", 64))
	disk := filepath.Join(profile, "state", "lima", "base", "disk")
	if err := os.MkdirAll(filepath.Dir(disk), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disk, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(data, false, "container-configure", "--json")
	if after, err := os.ReadFile(disk); err != nil || string(after) != "keep" {
		t.Fatal("existing VM data was modified")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Errorf("container must not be configured on top of an existing VM: %v", err)
	}
	if err := os.Rename(filepath.Join(profile, "state"), filepath.Join(dir, "retained")); err != nil {
		t.Fatal(err)
	}
	invoke(data, true, "container-configure", "--json")
	if got := invoke("", true, "name"); strings.TrimSpace(got) == "" {
		t.Fatal("configured container has no name")
	}

	// After serving starts, losing the container profile must not let a
	// missing VM on disk count as a stopped environment or a closed gate.
	serverCtx, cancel := context.WithCancel(context.Background())
	server := exec.CommandContext(serverCtx, bin, "serve")
	server.Env = env
	var logs bytes.Buffer
	server.Stdout, server.Stderr = &logs, &logs
	if err := server.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = server.Wait()
		if t.Failed() {
			t.Logf("controller: %.400s", logs.String())
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(profile, "control.json")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cloud controller unavailable")
		}
		time.Sleep(25 * time.Millisecond)
	}
	invoke(`{"username":"Tester","password":"temporary-test-password","confirm_password":"temporary-test-password"}`,
		true, "agent", "call", "account.create", "--input", "-")
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"network.pause", "environment.stop"} {
		out := invoke("", false, "agent", "call", op, "--wait", "5s")
		if !strings.Contains(out, `"status":"error"`) || strings.Contains(out, "account_locked") {
			t.Errorf("%s should report that the runtime cannot be verified: %.300s", op, out)
		}
		if op == "environment.stop" && !strings.Contains(out, "恢复原有容器配置") {
			t.Errorf("missing recovery advice: %.400s", out)
		}
	}
}
