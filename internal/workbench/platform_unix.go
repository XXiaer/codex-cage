//go:build !windows

package workbench

import (
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func terminateLegacy(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// sshSearchDirs are the root-managed directories where a Unix host installs
// its OpenSSH client, in order of preference. The established system path
// comes first, so macOS and ordinary Linux and BSD hosts keep running the
// client they always have. NixOS and GNU Guix System have no /usr/bin/ssh:
// their system profiles are symlinks into the read-only, root-owned store.
// The user's PATH, a project and the current directory are never searched:
// the workbench runs in folders the VM can write.
var sshSearchDirs = []string{"/usr/bin", "/run/current-system/sw/bin", "/run/current-system/profile/bin"}

// sshTrustedOwner must own the client and the directory it is in. Tests that
// build a stand-in host name their own account.
var sshTrustedOwner uint32 = 0

// sshExecutable is the first trusted OpenSSH client, as an absolute path with
// its symlinks resolved, or "" when the host has none.
func sshExecutable() string {
	for _, dir := range sshSearchDirs {
		if path, ok := host.TrustedExecutable(filepath.Join(dir, "ssh"), sshTrustedOwner); ok {
			return path
		}
	}
	return ""
}

func sshEnvironment() []string {
	return []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C", "TERM=xterm-256color"}
}
func defaultKeyboard() string {
	if runtime.GOOS == "darwin" {
		return "mac"
	}
	return "native"
}
