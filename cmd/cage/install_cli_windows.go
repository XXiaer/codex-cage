//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed terminal-path.ps1
var terminalPathScript []byte

func installTerminalCommand() int {
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	root := filepath.Dir(filepath.Dir(exe))
	if !strings.EqualFold(filepath.Base(filepath.Dir(exe)), "resources") {
		return fail(fmt.Errorf("请使用完整 Codex Cage 应用 resources 目录中的 cage.exe 安装终端命令"))
	}
	isCodexCage := false
	appName := "Cage"
	if info, err := os.Stat(filepath.Join(root, "CodexCage.exe")); err == nil && info.Mode().IsRegular() {
		isCodexCage = true
		appName = "Codex Cage"
	} else if info, err := os.Stat(filepath.Join(root, "Cage.exe")); err != nil || !info.Mode().IsRegular() {
		return fail(fmt.Errorf("请使用完整 Codex Cage 应用 resources 目录中的 cage.exe 安装终端命令"))
	}
	script, err := os.CreateTemp("", "cage-terminal-*.ps1")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(script.Name())
	psScript := string(terminalPathScript)
	args := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", script.Name(), "-InstallLocation", root}
	if isCodexCage {
		if !strings.Contains(psScript, "$RegistryKey") {
			psScript = strings.Replace(
				psScript,
				"[ValidateSet('Register', 'Unregister')][string]$Action = 'Register'",
				"[ValidateSet('Register', 'Unregister')][string]$Action = 'Register',\n    [string]$RegistryKey = 'Software\\ClaudeCage\\TerminalCommand'",
				1,
			)
			psScript = strings.Replace(
				psScript,
				"$currentUser.CreateSubKey('Software\\ClaudeCage\\TerminalCommand')",
				"$currentUser.CreateSubKey($RegistryKey)",
				1,
			)
		}
		args = append(args, "-RegistryKey", `Software\CodexCage\TerminalCommand`)
	}
	_, err = script.WriteString(psScript)
	closeErr := script.Close()
	if err != nil {
		return fail(err)
	}
	if closeErr != nil {
		return fail(closeErr)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe"), args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err = cmd.Run(); err != nil {
		return fail(err)
	}
	environment, _ := windows.UTF16PtrFromString("Environment")
	send := windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")
	_, _, _ = send.Call(0xffff, 0x001a, 0, uintptr(unsafe.Pointer(environment)), 2, 3000, 0)
	fmt.Printf("已注册 %s 终端命令，重新打开终端即可使用。\n", appName)
	return 0
}
