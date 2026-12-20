package desktopclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type DesktopFileOpen struct {
	ID      string `json:"id,omitempty"`
	Path    string `json:"path,omitempty"`
	Action  string `json:"action,omitempty"`
	Handled bool   `json:"handled,omitempty"`
}

// DesktopFile consumes one pending app request. The web bridge
// supplies only an opaque ID; the authenticated local controller owns its path.
func (ft NativeFiles) DesktopFile(id string) (map[string]any, error) {
	if !BrowserFileID.MatchString(id) {
		return nil, errors.New("文件打开标识无效")
	}
	client, connection, err := ft.open()
	if err != nil {
		return nil, err
	}
	defer client.Close()
	var request DesktopFileOpen
	err = DesktopOpenCall(client, map[string]string{"id": id, "stage": "claim"}, &request)
	if err != nil {
		return nil, err
	}
	if request.Handled {
		return map[string]any{"handled": true}, nil
	}
	if connection.Mode == "remote" {
		err = errors.New("此文件位于远程环境，请先在下载列表中保存到本机")
	} else if request.ID != id || !filepath.IsAbs(request.Path) || (request.Action != "open" && request.Action != "reveal") {
		err = errors.New("文件打开响应无效")
	} else {
		err = OpenHostFile(request.Path, request.Action)
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	completeErr := DesktopOpenCall(client, map[string]string{"id": id, "stage": "complete", "error": message}, nil)
	if err != nil {
		return nil, err
	}
	if completeErr != nil {
		return nil, completeErr
	}
	return map[string]any{"ok": true}, nil
}

func DesktopOpenCall(client *Controller, input map[string]string, output any) error {
	body, _ := json.Marshal(input)
	request, _ := http.NewRequest("POST", client.Origin+"/api/input/files/desktop/open", bytes.NewReader(body))
	request.Header.Set("Origin", client.Origin)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.HTTP.Do(request)
	if err != nil {
		return errors.New("文件操作连接已中断，请重新打开")
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 65537))
	if err != nil || len(data) > 65536 {
		return errors.New("文件操作响应无效")
	}
	if response.StatusCode != http.StatusOK {
		message := strings.TrimSpace(string(data))
		if message == "" {
			message = "文件打开请求已失效，请重新操作"
		}
		return errors.New(message)
	}
	if output != nil && json.Unmarshal(data, output) != nil {
		return errors.New("文件操作响应无效")
	}
	return nil
}

func HostOpenCommand(ctx context.Context, platform, path string, directory bool) *exec.Cmd {
	switch platform {
	case "darwin":
		return exec.CommandContext(ctx, "/usr/bin/open", "--", path)
	case "windows":
		if directory {
			return exec.CommandContext(ctx, "explorer.exe", path)
		}
		return exec.CommandContext(ctx, "rundll32.exe", "url.dll,FileProtocolHandler", path)
	default:
		return exec.CommandContext(ctx, "gio", "open", path)
	}
}

// hostOpenAction revalidates the target at the point of use. The controller
// decided the action earlier, but a shared project directory is guest-writable:
// the path can become a symlink or a script between that decision and here.
func HostOpenAction(path, action, platform string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || (!info.Mode().IsRegular() && !info.IsDir()) {
		return "", errors.New("文件已移动、删除或无法访问")
	}
	if action == "reveal" {
		return "reveal", nil
	}
	// Only a real directory may be opened, never a symlink or a regular file.
	// os.Stat would follow the symlink and could launch a script substituted
	// after safeOpenTarget classified the path as a directory.
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("只能打开 Cage 项目中的文件夹")
	}
	// On macOS a directory with an extension is a bundle (for example .app).
	// /usr/bin/open would launch its Contents/MacOS executable; files copied
	// through the guest share have no quarantine attribute to stop it.
	if platform == "darwin" && filepath.Ext(path) != "" {
		return "reveal", nil
	}
	return "open", nil
}

func OpenHostFile(path, action string) error {
	effective, err := HostOpenAction(path, action, runtime.GOOS)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if effective == "reveal" {
		return revealHostFile(ctx, path)
	}
	return launchHostFile(ctx, path, true)
}
