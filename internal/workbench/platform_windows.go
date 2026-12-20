package workbench

import (
	"errors"
	"os"
	"path/filepath"
)

func terminateLegacy(pid int) error {
	return errors.New("Windows 不支持接管未验证的旧版后台")
}

func sshExecutable() string {
	exe, _ := os.Executable()
	bundled := filepath.Join(filepath.Dir(exe), "runtime", "openssh", "ssh.exe")
	if st, err := os.Stat(bundled); err == nil && st.Mode().IsRegular() {
		return bundled
	}
	// Source tests and standalone developer builds can use Windows' official
	// optional client. Do not search a project-controlled PATH for ssh.exe.
	return filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "ssh.exe")
}
func sshEnvironment() []string {
	// OpenSSH needs Windows system directories but must not inherit keys,
	// SSH_AUTH_SOCK, proxy settings or user-supplied SSH configuration.
	// Win32-OpenSSH requires ProgramData before it initializes stderr.
	return []string{"SystemRoot=" + os.Getenv("SystemRoot"), "WINDIR=" + os.Getenv("WINDIR"), "ProgramData=" + os.Getenv("ProgramData"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir(), "PATH=" + filepath.Dir(sshExecutable()), "LANG=C", "LC_ALL=C", "TERM=xterm-256color"}
}
func defaultKeyboard() string { return "native" }
