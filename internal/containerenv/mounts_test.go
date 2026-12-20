package containerenv

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestMountPropagationDistinguishesPrivateAndIsolatedSharedRoot(t *testing.T) {
	host := "24 1 8:1 / / rw,relatime shared:1 - ext4 /dev/root rw\n"
	private := "755 705 0:65 / / rw,relatime - overlay overlay rw\n"
	state, err := rootMountPropagation(private, host)
	if err != nil || state.SharedGroup != 0 {
		t.Fatalf("private root: %+v %v", state, err)
	}
	shared := "755 705 0:65 / / rw,relatime shared:457 - overlay overlay rw\n"
	state, err = rootMountPropagation(shared, host)
	if err != nil || state.SharedGroup != 457 || !state.DetachedFromHost {
		t.Fatalf("isolated root: %+v %v", state, err)
	}
	for _, unsafe := range []string{
		"755 705 0:65 / / rw,relatime shared:457 master:1 - overlay overlay rw\n",
		"755 705 0:65 / / rw,relatime shared:1 - overlay overlay rw\n",
		"755 705 0:65 / / rw,relatime shared:broken - overlay overlay rw\n",
	} {
		if _, err := rootMountPropagation(unsafe, host); err == nil {
			t.Fatalf("accepted unsafe propagation: %s", unsafe)
		}
	}
}

func TestDirectShareRequiresAnEnabledHostFusePolicy(t *testing.T) {
	const kernel = "sys/module/apparmor/parameters/enabled"
	host := fstest.MapFS{kernel: {Data: []byte("Y\n")}}
	if hasFusePolicy(host) {
		t.Fatal("no fusermount3 policy installed")
	}
	host["etc/apparmor.d/fusermount3"] = &fstest.MapFile{}
	if !hasFusePolicy(host) {
		t.Fatal("Ubuntu FUSE policy missed")
	}
	for _, mode := range []string{"disable", "force-complain"} {
		marker := "etc/apparmor.d/" + mode + "/fusermount3"
		host[marker] = &fstest.MapFile{}
		if hasFusePolicy(host) {
			t.Fatalf("policy is in %s mode", mode)
		}
		delete(host, marker)
	}
	host[kernel].Data = []byte("N\n")
	if hasFusePolicy(host) {
		t.Fatal("AppArmor disabled")
	}
}

func TestShareMountLaunchesSSHFSWithUnprivilegedOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the mount runs in a Linux guest")
	}
	bin := t.TempDir()
	for name, script := range map[string]string{
		"id":    `case "$1" in -un) echo "$OWNER";; -u|-g) echo 1000;; *) exit 1;; esac`,
		"sshfs": `printf '%s\n' sshfs "$@"`,
		"sudo":  `printf '%s\n' sudo "$@"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	source, target := "/host/it's a #project $(echo bad)", "/home/work/项目 ' $HOME"
	options := "slave,allow_other,cache=no,nodev,nosuid,uid=1000,gid=1000,entry_timeout=20"
	run := func(m ShareMount, owner string) ([]string, error) {
		cmd := exec.Command("/bin/sh", "-c", m.Command(source, options))
		cmd.Env = []string{"PATH=" + bin, "OWNER=" + owner}
		out, err := cmd.CombinedOutput()
		return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), err
	}
	ordinary := NewShareMount(t.TempDir(), target)
	want := []string{"sshfs", ":" + source, target, "-o", options}
	if got, err := run(ordinary, "dev"); err != nil || !slices.Equal(got, want) {
		t.Fatalf("ordinary guest %q, err=%v", got, err)
	}
	direct := ShareMount{target: target, direct: true}
	want = []string{"sudo", "-n", "/usr/bin/setpriv", "--clear-groups", "/sbin/mount.fuse3", ":" + source, target, "-t", "sshfs", "-o", options + ",setuid=dev,drop_privileges"}
	if got, err := run(direct, "dev"); err != nil || !slices.Equal(got, want) {
		t.Fatalf("direct mount %q, err=%v", got, err)
	}
	for _, bad := range []string{"", "root", "dev,setuid=root"} {
		if got, err := run(direct, bad); err == nil || got[0] == "sudo" {
			t.Fatalf("unsafe owner %q reached mount: %q", bad, got)
		}
	}
}
